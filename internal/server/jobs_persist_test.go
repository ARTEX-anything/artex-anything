package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// submitAnswersJSON converts the survey YAML fixture into a submit_answers
// tool-call input ({"answers": {...}}), the way the surveyor's scripted
// provider feeds it in the wizard package's interview tests.
func submitAnswersJSON(t *testing.T) string {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(wizardAnswersYAML), &m); err != nil {
		t.Fatalf("parsing fixture YAML: %v", err)
	}
	b, err := json.Marshal(map[string]any{"answers": m})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// postJob posts a job and returns the created id.
func postJob(t *testing.T, f *serverFixture, body string) string {
	t.Helper()
	res := f.do("POST", "/api/jobs", body)
	if res.Code != http.StatusAccepted {
		t.Fatalf("job create: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		ID string `json:"id"`
	}
	decodeInto(t, res, &out)
	if out.ID == "" {
		t.Fatalf("job create returned no id: %s", res.Body.String())
	}
	return out.ID
}

// The reported bug: a job and its generated pack vanished after a page
// refresh. Regression: job state persists to <DataDir>/jobs/<id>.json, the
// list endpoint serves it back after "refresh" (a second handler over the
// same data dir), and the generated pack is listed by /api/packs.
func TestJobPersistenceRoundTrip(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	id := postJob(t, f, fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML)))

	out := waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("wizard job: status=%s error=%v", out["status"], out["error"])
	}

	// The state file exists and carries the full record.
	b, err := os.ReadFile(filepath.Join(f.dataDir, "jobs", id+".json"))
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var rec jobRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("state file JSON: %v", err)
	}
	if rec.Status != jobDone || rec.Kind != "wizard" || len(rec.Log) == 0 {
		t.Errorf("state record = %+v", rec)
	}
	res, ok := rec.Result.(map[string]any)
	if !ok {
		t.Fatalf("state record result: %+v", rec.Result)
	}
	if res["packName"] != "wizard-test-pack" || res["packDir"] == "" {
		t.Errorf("state record result = %+v", res)
	}
	if v, ok := res["validation"].(map[string]any); !ok || v["pass"] != true {
		t.Errorf("state record validation = %+v", res["validation"])
	}

	// GET /api/jobs/:id serves the same record shape (the refresh path).
	res2 := f.do("GET", "/api/jobs/"+id, "")
	var got jobRecord
	decodeInto(t, res2, &got)
	if got.Status != jobDone || got.ID != id || got.Result == nil {
		t.Errorf("job get = %+v", got)
	}

	// GET /api/jobs lists it (newest first).
	res2 = f.do("GET", "/api/jobs", "")
	var list struct {
		Jobs []jobRecord `json:"jobs"`
	}
	decodeInto(t, res2, &list)
	if len(list.Jobs) != 1 || list.Jobs[0].ID != id {
		t.Fatalf("job list = %+v", list.Jobs)
	}

	// A second server boot over the same data dir still serves the job —
	// this is the "page refreshed, is it still there?" guarantee.
	deps := Deps{
		Manager:   f.srv.mgr,
		DataDir:   f.dataDir,
		PacksDir:  f.packsDir,
		Addr:      "127.0.0.1:0",
		Model:     "test-model",
		UIHandler: testUI(),
	}
	h2, s2, err := Handler(deps)
	if err != nil {
		t.Fatal(err)
	}
	// Handler opens its own app.db on the shared data dir; release the handle
	// before TempDir cleanup (Windows file lock).
	t.Cleanup(func() { _ = s2.appdb.Close() })
	if j := s2.jobs.get(id); j == nil {
		t.Errorf("replayed job table lost %s", id)
	} else if rec := j.record(); rec.Status != jobDone {
		t.Errorf("replayed job status = %s, want done", rec.Status)
	}
	req := httptest.NewRequest("GET", "/api/jobs/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"wizard-test-pack"`) {
		t.Errorf("replayed GET /api/jobs/:id = %d %s", rec2.Code, rec2.Body.String())
	}
}

// A job found running in the state dir at boot is an orphan: the process
// that owned it is gone. The sweep marks it failed with the interrupted
// error and rewrites the state file.
func TestJobBootInterruptedMarking(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	jobsDir := filepath.Join(f.dataDir, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := jobRecord{
		ID:        "job-1700000000-7",
		Kind:      "interview",
		Status:    jobRunning,
		CreatedAt: time.Now().Add(-time.Hour),
		Params:    map[string]any{"description": "lost interview"},
		Log:       []string{"12:00:00 interview starting (non-interactive)"},
	}
	b, _ := json.Marshal(orphan)
	if err := os.WriteFile(filepath.Join(jobsDir, orphan.ID+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	// Boot a second server over the same data dir.
	_, s2, err := Handler(Deps{
		Manager:   f.srv.mgr,
		DataDir:   f.dataDir,
		PacksDir:  f.packsDir,
		Addr:      "127.0.0.1:0",
		Model:     "test-model",
		UIHandler: testUI(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Release the second server's app.db handle before TempDir cleanup.
	t.Cleanup(func() { _ = s2.appdb.Close() })
	j := s2.jobs.get(orphan.ID)
	if j == nil {
		t.Fatalf("orphan not replayed")
	}
	rec := j.record()
	if rec.Status != jobFailed || rec.Error != "interrupted by server restart" {
		t.Errorf("orphan record = %+v", rec)
	}
	// The state file was rewritten to the failed status.
	b, err = os.ReadFile(filepath.Join(jobsDir, orphan.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted jobRecord
	if err := json.Unmarshal(b, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status != jobFailed || persisted.Error != "interrupted by server restart" {
		t.Errorf("persisted orphan = %+v", persisted)
	}
	if len(persisted.Log) != 1 || persisted.Log[0] != orphan.Log[0] {
		t.Errorf("orphan log lost: %+v", persisted.Log)
	}

	// Terminal records are replayed untouched.
	done := jobRecord{ID: "job-1700000000-8", Kind: "verify", Status: jobDone, CreatedAt: time.Now().Add(-2 * time.Hour)}
	b, _ = json.Marshal(done)
	if err := os.WriteFile(filepath.Join(jobsDir, done.ID+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, s3, err := Handler(Deps{Manager: f.srv.mgr, DataDir: f.dataDir, PacksDir: f.packsDir, Addr: "127.0.0.1:0", UIHandler: testUI()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s3.appdb.Close() })
	if j := s3.jobs.get(done.ID); j == nil || j.record().Status != jobDone || j.record().Error != "" {
		t.Errorf("done record replayed as %+v", j)
	}
}

// GET /api/jobs is newest-first and capped at 100.
func TestJobListOrderAndCap(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	base := time.Now().Add(-24 * time.Hour)
	for i := 0; i < jobListMax+5; i++ {
		j := f.srv.jobs.create("verify", nil)
		// Deterministic ages: create() stamps wall-clock now; backdate after.
		j.mu.Lock()
		j.CreatedAt = base.Add(time.Duration(i) * time.Second)
		j.mu.Unlock()
		f.srv.jobs.persist(j)
	}
	res := f.do("GET", "/api/jobs", "")
	var list struct {
		Jobs []jobRecord `json:"jobs"`
	}
	decodeInto(t, res, &list)
	if len(list.Jobs) != jobListMax {
		t.Fatalf("len(jobs) = %d, want %d", len(list.Jobs), jobListMax)
	}
	for i := 1; i < len(list.Jobs); i++ {
		if list.Jobs[i-1].CreatedAt.Before(list.Jobs[i].CreatedAt) {
			t.Fatalf("list not newest-first at %d: %+v", i, list.Jobs[i-1:i+1])
		}
	}
	if want := base.Add(time.Duration(jobListMax+4) * time.Second); !list.Jobs[0].CreatedAt.Equal(want) {
		t.Errorf("newest job missing: first = %+v (want created_at %s)", list.Jobs[0], want)
	}
}

// An existing target directory that is not wizard-generated fails the job
// cleanly — path and reason in the result, nothing clobbered.
func TestJobDirCollisionFailsCleanly(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	target := filepath.Join(f.packsDir, "wizard-test-pack")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	human := filepath.Join(target, "notes.md")
	if err := os.WriteFile(human, []byte("human notes"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := postJob(t, f, fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML)))
	out := waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobFailed {
		t.Fatalf("collision job status = %s, want failed: %+v", out["status"], out)
	}
	if !strings.Contains(out["error"].(string), target) {
		t.Errorf("error does not name the path: %v", out["error"])
	}
	res, _ := out["result"].(map[string]any)
	if res == nil || res["reason"] == nil || res["packDir"] != target {
		t.Fatalf("collision result = %+v", res)
	}
	// The human file survived; no pack.yaml appeared.
	if b, err := os.ReadFile(human); err != nil || string(b) != "human notes" {
		t.Errorf("human file clobbered: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(target, "pack.yaml")); !os.IsNotExist(err) {
		t.Errorf("pack.yaml written into a human directory: %v", err)
	}
}

// Regeneration is allowed only for wizard-generated targets AND an explicit
// overwrite:true — and a human directory refuses overwrite even then.
func TestJobOverwriteRules(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	answers := fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s}}`,
		mustJSONString(t, wizardAnswersYAML))
	overwrite := fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s,"overwrite":true}}`,
		mustJSONString(t, wizardAnswersYAML))

	// First generation lands in PacksDir and lists on the packs page.
	id := postJob(t, f, answers)
	out := waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("first generate: %v", out)
	}

	// Rerun without overwrite: failed, target untouched (still valid pack).
	id = postJob(t, f, answers)
	out = waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobFailed {
		t.Fatalf("rerun without overwrite: status=%s %+v", out["status"], out)
	}
	res, _ := out["result"].(map[string]any)
	if reason, _ := res["reason"].(string); !strings.Contains(reason, "overwrite:true") {
		t.Errorf("rerun reason = %q", reason)
	}

	// Rerun with overwrite:true: the wizard-marked dir regenerates.
	id = postJob(t, f, overwrite)
	out = waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("overwrite rerun: %v", out)
	}
	res2 := f.do("GET", "/api/packs?validate=1", "")
	var packs struct {
		Packs []packDTO `json:"packs"`
	}
	decodeInto(t, res2, &packs)
	var found *packDTO
	for i := range packs.Packs {
		if packs.Packs[i].Dir == "wizard-test-pack" {
			found = &packs.Packs[i]
		}
	}
	if found == nil || found.Valid == nil || !*found.Valid {
		t.Fatalf("regenerated pack listing = %+v", packs.Packs)
	}

	// A human directory with overwrite:true still refuses (no marker).
	human := filepath.Join(f.packsDir, "human-domain")
	if err := os.MkdirAll(human, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(human, "hand-made.yaml"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	humanAnswers := strings.Replace(wizardAnswersYAML, "wizard-test-pack", "human-domain", 1)
	id = postJob(t, f, fmt.Sprintf(`{"kind":"wizard","params":{"answers":%s,"overwrite":true}}`,
		mustJSONString(t, humanAnswers)))
	out = waitForJob(t, f, id, 30*time.Second)
	if s, _ := out["status"].(string); s != jobFailed {
		t.Fatalf("overwrite of human dir: status=%s %+v", out["status"], out)
	}
	if b, err := os.ReadFile(filepath.Join(human, "hand-made.yaml")); err != nil || string(b) != "x" {
		t.Errorf("human dir clobbered: %v %q", err, b)
	}
}

// The interview job builds a real surveyor over the injected provider, runs
// it non-interactively with the description seed, streams the survey into
// the job log, and lands the generated pack in PacksDir (listed by the packs
// handler).
func TestJobInterviewScriptedProvider(t *testing.T) {
	prov := &scriptProvider{turns: []scriptTurn{
		{tool: "submit_answers", input: submitAnswersJSON(t)},
		{text: "interview complete; assumed defaults where the user was unavailable"},
	}}
	f := newTestServer(t, fixtureOpts{provider: prov})

	body := fmt.Sprintf(`{"kind":"interview","params":{"description":%s}}`,
		mustJSONString(t, "Survey a bug-triage domain; the user is not available."))
	id := postJob(t, f, body)
	out := waitForJob(t, f, id, 60*time.Second)
	if s, _ := out["status"].(string); s != jobDone {
		t.Fatalf("interview job: status=%s error=%v log=%v", out["status"], out["error"], out["log"])
	}

	// Result contract shape.
	res, _ := out["result"].(map[string]any)
	if res["packName"] != "wizard-test-pack" || res["packDir"] == "" {
		t.Fatalf("interview result = %+v", res)
	}
	v, _ := res["validation"].(map[string]any)
	if v == nil || v["pass"] != true {
		t.Fatalf("interview validation = %+v", res["validation"])
	}

	// The pack landed in PacksDir and the packs handler lists it valid.
	if _, err := os.Stat(filepath.Join(f.packsDir, "wizard-test-pack", "pack.yaml")); err != nil {
		t.Fatalf("generated pack.yaml: %v", err)
	}
	res2 := f.do("GET", "/api/packs?validate=1", "")
	var packs struct {
		Packs []packDTO `json:"packs"`
	}
	decodeInto(t, res2, &packs)
	found := false
	for _, p := range packs.Packs {
		if p.Dir == "wizard-test-pack" && p.Valid != nil && *p.Valid {
			found = true
		}
	}
	if !found {
		t.Fatalf("generated pack not listed valid: %+v", packs.Packs)
	}

	// The survey transcript flowed into the job log (and persisted).
	logLines, _ := out["log"].([]any)
	var sawStart, sawGenerated bool
	for _, l := range logLines {
		if s, _ := l.(string); strings.Contains(s, "interview starting") {
			sawStart = true
		}
		if s, _ := l.(string); strings.Contains(s, "pack generated at") {
			sawGenerated = true
		}
	}
	if !sawStart || !sawGenerated {
		t.Errorf("job log = %v", logLines)
	}
	b, err := os.ReadFile(filepath.Join(f.dataDir, "jobs", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec jobRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Status != jobDone || len(rec.Log) == 0 || rec.Params["description"] == "" {
		t.Errorf("interview state record = %+v", rec)
	}
}

// slugPackName: kebab-conforming, never empty, description-shaped.
func TestSlugPackName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Autonomous Bug Triage & Fix!", "autonomous-bug-triage-fix"},
		{"  contract  review  ", "contract-review"},
		{"123 机器人", "pack-123"},
		{"!!!", "interview-pack"},
		{"", "interview-pack"},
	}
	for _, c := range cases {
		if got := slugPackName(c.in); got != c.want {
			t.Errorf("slugPackName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := slugPackName(strings.Repeat("domain ", 20))
	if len(long) > 48 || !strings.HasPrefix(long, "domain") {
		t.Errorf("long slug = %q (len %d)", long, len(long))
	}
}
