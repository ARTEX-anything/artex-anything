package server

// jobs_answers_test.go — the interview question queue: ask_user questions
// surface as pending entries on the persisted job record, the UI answers
// them via POST /api/jobs/:id/answers, the surveyor proceeds with the
// answer, and the abstain paths (answer timeout, unknown/duplicate index)
// behave per the pinned JSON contract (docs/design/03-server-api.md).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// interviewQuestionScript scripts the provider for a one-question interview:
// ask_user, then a valid submit (pack named packName, so concurrent
// interview fixtures in one test never collide in PacksDir), then the
// closing summary.
func interviewQuestionScript(t *testing.T, packName string) []scriptTurn {
	t.Helper()
	submit := submitAnswersJSON(t)
	if packName != "wizard-test-pack" {
		var doc struct {
			Answers map[string]any `json:"answers"`
		}
		if err := json.Unmarshal([]byte(submit), &doc); err != nil {
			t.Fatal(err)
		}
		doc.Answers["domain"].(map[string]any)["name"] = packName
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		submit = string(b)
	}
	return []scriptTurn{
		{tool: "ask_user", input: `{"question":"What command proves a triage is good?","why_it_matters":"goal.command becomes the prover"}`},
		{tool: "submit_answers", input: submit},
		{text: "interview complete"},
	}
}

// jobQuestions fetches a job record and returns its questions list (the
// interview contract: the field is always present on interview jobs).
func jobQuestions(t *testing.T, f *serverFixture, id string) []jobQuestion {
	t.Helper()
	res := f.do("GET", "/api/jobs/"+id, "")
	if res.Code != http.StatusOK {
		t.Fatalf("job get: %d %s", res.Code, res.Body.String())
	}
	var rec jobRecord
	decodeInto(t, res, &rec)
	return rec.Questions
}

// waitPendingQuestion polls a job until a pending question with the given
// index exists, returning the questions list.
func waitPendingQuestion(t *testing.T, f *serverFixture, id string, index int) []jobQuestion {
	t.Helper()
	var qs []jobQuestion
	ok := waitForNoFail(15*time.Second, func() bool {
		qs = jobQuestions(t, f, id)
		for _, q := range qs {
			if q.Index == index && q.Status == questionPending {
				return true
			}
		}
		return false
	})
	if !ok {
		t.Fatalf("no pending question %d; questions = %+v", index, qs)
	}
	return qs
}

// Happy path: the surveyor asks, the question surfaces pending on the job
// (in memory AND persisted), the UI answers it through the route, and the
// interview proceeds with that answer to a generated pack. The question and
// the answer are journalled into the job log.
func TestJobInterviewUIAnsweredQuestion(t *testing.T) {
	prov := &scriptProvider{turns: interviewQuestionScript(t, "wizard-test-pack")}
	f := newTestServer(t, fixtureOpts{provider: prov})

	id := postJob(t, f, `{"kind":"interview","params":{"description":"Survey a bug-triage domain."}}`)

	// The pending question appears while the interview is still running —
	// in the served record and in the persisted state file.
	qs := waitPendingQuestion(t, f, id, 1)
	if len(qs) != 1 {
		t.Fatalf("questions = %+v, want exactly one", qs)
	}
	q := qs[0]
	if q.Question != "What command proves a triage is good?" {
		t.Errorf("question = %q", q.Question)
	}
	if q.Why != "goal.command becomes the prover" {
		t.Errorf("why = %q", q.Why)
	}
	if q.Status != questionPending || q.Answer != "" || q.AnsweredAt != nil {
		t.Errorf("pending entry shape = %+v", q)
	}
	b, err := os.ReadFile(filepath.Join(f.dataDir, "jobs", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted jobRecord
	if err := json.Unmarshal(b, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Questions) != 1 || persisted.Questions[0].Status != questionPending {
		t.Errorf("persisted questions = %+v", persisted.Questions)
	}

	// Answer it through the pinned route contract.
	res := f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"go test ./..."}`)
	if res.Code != http.StatusOK {
		t.Fatalf("answer route: %d %s", res.Code, res.Body.String())
	}
	var answered struct {
		Question jobQuestion `json:"question"`
	}
	decodeInto(t, res, &answered)
	if answered.Question.Status != questionAnswered || answered.Question.Answer != "go test ./..." {
		t.Errorf("answered response = %+v", answered.Question)
	}
	if answered.Question.AnsweredAt == nil {
		t.Errorf("answered_at not set: %+v", answered.Question)
	}

	// The interview proceeds with the answer and generates the pack.
	out := waitForJob(t, f, id, 60*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("interview job: status=%s error=%v log=%v", out["status"], out["error"], out["log"])
	}
	if _, err := os.Stat(filepath.Join(f.packsDir, "wizard-test-pack", "pack.yaml")); err != nil {
		t.Errorf("generated pack.yaml: %v", err)
	}

	// The final record: answered entry persisted; question + answer in the log.
	qs = jobQuestions(t, f, id)
	if len(qs) != 1 || qs[0].Status != questionAnswered || qs[0].Answer != "go test ./..." || qs[0].AnsweredAt == nil {
		t.Errorf("final questions = %+v", qs)
	}
	res = f.do("GET", "/api/jobs/"+id, "")
	var rec jobRecord
	decodeInto(t, res, &rec)
	var sawQuestion, sawAnswer bool
	for _, line := range rec.Log {
		if strings.Contains(line, "question 1/12: What command proves a triage is good?") {
			sawQuestion = true
		}
		if strings.Contains(line, "answer to question 1: go test ./...") {
			sawAnswer = true
		}
	}
	if !sawQuestion || !sawAnswer {
		t.Errorf("job log missing question/answer journal lines; log = %v", rec.Log)
	}
}

// The abstain path: with no UI answer within answerTimeoutSeconds, the entry
// is marked abstained, the surveyor defaults, and the job still completes.
func TestJobInterviewAnswerTimeoutAbstains(t *testing.T) {
	prov := &scriptProvider{turns: interviewQuestionScript(t, "timeout-abstain-pack")}
	f := newTestServer(t, fixtureOpts{provider: prov})

	id := postJob(t, f, `{"kind":"interview","params":{"description":"Survey a bug-triage domain.","answerTimeoutSeconds":1}}`)
	waitPendingQuestion(t, f, id, 1)

	out := waitForJob(t, f, id, 60*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("timeout interview: status=%s error=%v", out["status"], out["error"])
	}
	qs := jobQuestions(t, f, id)
	if len(qs) != 1 {
		t.Fatalf("questions = %+v", qs)
	}
	if qs[0].Status != questionAbstained {
		t.Errorf("status = %q, want abstained", qs[0].Status)
	}
	if qs[0].Answer != "" || qs[0].AnsweredAt != nil {
		t.Errorf("abstained entry = %+v", qs[0])
	}
	// The abstention is journalled too.
	res := f.do("GET", "/api/jobs/"+id, "")
	var rec jobRecord
	decodeInto(t, res, &rec)
	saw := false
	for _, line := range rec.Log {
		if strings.Contains(line, "question 1 abstained: no answer within 1s") {
			saw = true
		}
	}
	if !saw {
		t.Errorf("no abstain journal line; log = %v", rec.Log)
	}
}

// Route error contract: 404 unknown job; 409 for unknown index, for a job
// without questions, and for a double answer; 400 for an empty answer.
func TestJobAnswerRouteErrors(t *testing.T) {
	prov := &scriptProvider{turns: interviewQuestionScript(t, "answer-route-pack")}
	f := newTestServer(t, fixtureOpts{provider: prov})

	// Unknown job → 404.
	res := f.do("POST", "/api/jobs/does-not-exist/answers", `{"index":1,"answer":"x"}`)
	if res.Code != http.StatusNotFound {
		t.Errorf("unknown job: %d, want 404", res.Code)
	}

	// Empty answer → 400 (questions abstain via the timeout, never blank).
	id := postJob(t, f, `{"kind":"interview","params":{"description":"Survey a bug-triage domain."}}`)
	res = f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"  "}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("empty answer: %d, want 400", res.Code)
	}
	// Unknown index while nothing is pending yet → 409.
	res = f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"x"}`)
	if res.Code != http.StatusConflict {
		t.Errorf("no pending question: %d, want 409", res.Code)
	}

	// A wizard job has no questions: any index is a 409.
	wid := postJob(t, f, fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML)))
	res = f.do("POST", "/api/jobs/"+wid+"/answers", `{"index":1,"answer":"x"}`)
	if res.Code != http.StatusConflict {
		t.Errorf("wizard job answer: %d, want 409", res.Code)
	}
	// And the wizard job was not disturbed by the stray answer.
	waitForJob(t, f, wid, 30*time.Second)

	// Double answer → 409: the first wins, the second finds no pending entry.
	waitPendingQuestion(t, f, id, 1)
	res = f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"first"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("first answer: %d %s", res.Code, res.Body.String())
	}
	res = f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"second"}`)
	if res.Code != http.StatusConflict {
		t.Errorf("double answer: %d, want 409", res.Code)
	}
	// Unknown index on a job that HAS questions → still 409.
	res = f.do("POST", "/api/jobs/"+id+"/answers", `{"index":99,"answer":"x"}`)
	if res.Code != http.StatusConflict {
		t.Errorf("unknown index: %d, want 409", res.Code)
	}
	// The first answer stands.
	qs := jobQuestions(t, f, id)
	if len(qs) != 1 || qs[0].Answer != "first" {
		t.Errorf("questions after double answer = %+v", qs)
	}
	// Let the interview settle (abstains by default timeout? No — answered;
	// the submit turn runs and the job completes).
	out := waitForJob(t, f, id, 60*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("answered interview: status=%s error=%v", out["status"], out["error"])
	}
}

// The questions queue survives a server restart: a replayed interview job
// serves the same answered entry (the persisted record is the contract).
func TestJobQuestionsPersistAcrossRestart(t *testing.T) {
	prov := &scriptProvider{turns: interviewQuestionScript(t, "restart-answers-pack")}
	f := newTestServer(t, fixtureOpts{provider: prov})

	id := postJob(t, f, `{"kind":"interview","params":{"description":"Survey a bug-triage domain."}}`)
	waitPendingQuestion(t, f, id, 1)
	res := f.do("POST", "/api/jobs/"+id+"/answers", `{"index":1,"answer":"go test ./..."}`)
	if res.Code != http.StatusOK {
		t.Fatalf("answer route: %d %s", res.Code, res.Body.String())
	}
	waitForJob(t, f, id, 60*time.Second)

	deps := Deps{
		Manager:   f.srv.mgr,
		DataDir:   f.dataDir,
		PacksDir:  f.packsDir,
		Addr:      "127.0.0.1:0",
		Model:     "test-model",
		UIHandler: testUI(),
	}
	_, s2, err := Handler(deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.appdb.Close() })
	j := s2.jobs.get(id)
	if j == nil {
		t.Fatalf("replayed job table lost %s", id)
	}
	qs := j.record().Questions
	if len(qs) != 1 || qs[0].Status != questionAnswered || qs[0].Answer != "go test ./..." || qs[0].AnsweredAt == nil {
		t.Errorf("replayed questions = %+v", qs)
	}
}
