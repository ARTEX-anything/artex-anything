// jobs_store.go — persistent job state for the packs-page jobs table.
//
// Every job is mirrored to <DataDir>/jobs/<id>.json (jobRecord): id, kind,
// status (pending|running|done|failed), created_at, params, the log tail,
// the result, and the error. The in-memory table keeps live jobs executable
// for the current process AND replays the persisted records at boot, so the
// packs page can list and inspect jobs across a server restart. Jobs found
// in a non-terminal state at boot are orphans (the process that ran them is
// gone): they are marked failed with the "interrupted by server restart"
// error — the same reconciliation the manager applies to tasks.
package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// jobStatus values (the contract enum in docs/design/03-server-api.md).
const (
	jobPending = "pending"
	jobRunning = "running"
	jobDone    = "done"
	jobFailed  = "failed"
)

// interruptedErr is the error stamped on jobs found running at boot: the
// process that owned them is gone, so no terminal status will ever arrive.
const interruptedErr = "interrupted by server restart"

// jobListMax caps GET /api/jobs (newest-first).
const jobListMax = 100

// jobQuestion status values (the questions[] contract on interview jobs).
const (
	questionPending   = "pending"   // awaiting POST /api/jobs/:id/answers
	questionAnswered  = "answered"  // the UI answered; the surveyor proceeds with it
	questionAbstained = "abstained" // answer timeout or cancellation: the surveyor defaulted
)

// jobQuestion is one ask_user question surfaced to the UI for answering
// (interview jobs only; persisted in the job record and served by GET
// /api/jobs/:id). Index is the surveyor's 1-based ask counter, matching its
// "[question N/M]" narration in the log.
type jobQuestion struct {
	Index      int        `json:"index"`
	Question   string     `json:"question"`
	Why        string     `json:"why,omitempty"`
	Status     string     `json:"status"`
	Answer     string     `json:"answer"`
	AnsweredAt *time.Time `json:"answered_at"`
}

// jobRecord is the persisted (and served) job document.
type jobRecord struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Status    string         `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
	Params    map[string]any `json:"params,omitempty"`
	// Log is the retained tail (jobLogMax lines, "15:04:05 "-prefixed).
	Log []string `json:"log,omitempty"`
	// Questions are the interview's ask_user questions and their answers
	// (interview jobs; always present — empty until the surveyor asks).
	Questions []jobQuestion `json:"questions,omitempty"`
	Result    any           `json:"result,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// job is one job — live (this process) or replayed (loaded at boot). All
// mutable fields sit behind mu; the jobTable mutex only guards the map.
type job struct {
	mu sync.Mutex

	ID        string
	Kind      string
	Status    string
	CreatedAt time.Time
	Params    map[string]any

	log       []string
	questions []jobQuestion
	result    any
	err       string
}

// record snapshots the job under its lock.
func (j *job) record() jobRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec := jobRecord{
		ID:        j.ID,
		Kind:      j.Kind,
		Status:    j.Status,
		CreatedAt: j.CreatedAt,
		Params:    j.Params,
		Result:    j.result,
		Error:     j.err,
	}
	if len(j.log) > 0 {
		rec.Log = append([]string(nil), j.log...)
	}
	if len(j.questions) > 0 || j.Kind == "interview" {
		// Interview jobs always expose questions (an empty list until the
		// surveyor asks); other kinds omit the field entirely.
		rec.Questions = make([]jobQuestion, len(j.questions))
		copy(rec.Questions, j.questions)
	}
	return rec
}

// addLogf appends one line to the log tail and persists the record.
func (t *jobTable) addLogf(j *job, format string, args ...any) {
	j.mu.Lock()
	j.log = append(j.log, time.Now().Format("15:04:05 ")+fmt.Sprintf(format, args...))
	if len(j.log) > jobLogMax {
		j.log = j.log[len(j.log)-jobLogMax:]
	}
	j.mu.Unlock()
	t.persist(j)
}

// appendQuestion records a pending ask_user question on a live interview job
// and persists. The UI learns of it by polling GET /api/jobs/:id (jobs have
// no SSE fanout — the log stream is server-wide, so the persisted record is
// the live view too).
func (t *jobTable) appendQuestion(j *job, q jobQuestion) {
	j.mu.Lock()
	j.questions = append(j.questions, q)
	j.mu.Unlock()
	t.persist(j)
}

// answerQuestion marks the pending question with the given index answered
// (answer + answered_at now) and persists. False when no PENDING question
// carries that index — unknown index or already answered/abstained (the
// POST route's 409). The interview goroutine observes the answer by polling
// answerOf.
func (t *jobTable) answerQuestion(j *job, index int, answer string) (jobQuestion, bool) {
	j.mu.Lock()
	var out jobQuestion
	ok := false
	for i := range j.questions {
		if j.questions[i].Index == index && j.questions[i].Status == questionPending {
			now := time.Now()
			j.questions[i].Status = questionAnswered
			j.questions[i].Answer = answer
			j.questions[i].AnsweredAt = &now
			out = j.questions[i]
			ok = true
			break
		}
	}
	j.mu.Unlock()
	if ok {
		t.persist(j)
	}
	return out, ok
}

// abstainQuestion marks the pending question with the given index abstained
// (answer timeout or interview cancellation): the surveyor defaulted without
// a user answer.
func (t *jobTable) abstainQuestion(j *job, index int) {
	j.mu.Lock()
	matched := false
	for i := range j.questions {
		if j.questions[i].Index == index && j.questions[i].Status == questionPending {
			j.questions[i].Status = questionAbstained
			matched = true
		}
	}
	j.mu.Unlock()
	if matched {
		t.persist(j)
	}
}

// answerOf returns the stored answer once the question with the given index
// has been answered (the waiter's poll read).
func (t *jobTable) answerOf(j *job, index int) (string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := range j.questions {
		if j.questions[i].Index == index && j.questions[i].Status == questionAnswered {
			return j.questions[i].Answer, true
		}
	}
	return "", false
}

// setStatus transitions the status (and error) and persists the record.
func (t *jobTable) setStatus(j *job, status, errMsg string) {
	j.mu.Lock()
	j.Status = status
	j.err = errMsg
	j.mu.Unlock()
	t.persist(j)
}

// setResult stores the terminal result payload and persists the record.
func (t *jobTable) setResult(j *job, result any) {
	j.mu.Lock()
	j.result = result
	j.mu.Unlock()
	t.persist(j)
}

// jobTable is the job registry: in-memory execution for the live process,
// backed by one JSON state file per job under <DataDir>/jobs.
type jobTable struct {
	mu   sync.Mutex
	dir  string // <DataDir>/jobs; "" disables persistence (callers without a data dir)
	jobs map[string]*job
	seq  int
}

// newJobTable opens (and creates) the jobs state dir under dataDir, replays
// the persisted records, and sweeps boot orphans (pending/running → failed,
// "interrupted by server restart"). An empty dataDir gives an in-memory-only
// table (used when no data dir is configured).
func newJobTable(dataDir string) *jobTable {
	t := &jobTable{jobs: map[string]*job{}}
	if dataDir == "" {
		return t
	}
	t.dir = filepath.Join(dataDir, "jobs")
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return t // no state dir yet: nothing to replay
	}
	var swept []*job
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(t.dir, e.Name()))
		if err != nil {
			continue
		}
		var rec jobRecord
		if err := json.Unmarshal(b, &rec); err != nil || rec.ID == "" {
			continue // unreadable state file: skip, never crash the boot
		}
		j := &job{
			ID:        rec.ID,
			Kind:      rec.Kind,
			Status:    rec.Status,
			CreatedAt: rec.CreatedAt,
			Params:    rec.Params,
			log:       rec.Log,
			questions: rec.Questions,
			result:    rec.Result,
			err:       rec.Error,
		}
		// Boot orphan: a non-terminal status means the owning process died.
		if j.Status == jobPending || j.Status == jobRunning {
			j.Status = jobFailed
			j.err = interruptedErr
			swept = append(swept, j)
		}
		t.jobs[j.ID] = j
		// Keep the id sequence clear of replayed ids (same-second restarts).
		if n := jobIDSeq(j.ID); n > t.seq {
			t.seq = n
		}
	}
	for _, j := range swept {
		t.persist(j)
	}
	return t
}

// create registers a new pending job and persists it.
func (t *jobTable) create(kind string, params map[string]any) *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	j := &job{
		ID:        fmt.Sprintf("job-%d-%d", time.Now().Unix(), t.seq),
		Kind:      kind,
		Status:    jobPending,
		CreatedAt: time.Now(),
		Params:    params,
	}
	t.jobs[j.ID] = j
	t.persist(j)
	return j
}

// get returns the job with the id (live or replayed); nil when unknown.
func (t *jobTable) get(id string) *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.jobs[id]
}

// list returns up to jobListMax job records, newest first.
func (t *jobTable) list() []jobRecord {
	t.mu.Lock()
	all := make([]*job, 0, len(t.jobs))
	for _, j := range t.jobs {
		all = append(all, j)
	}
	t.mu.Unlock()
	sort.Slice(all, func(i, k int) bool {
		if !all[i].CreatedAt.Equal(all[k].CreatedAt) {
			return all[i].CreatedAt.After(all[k].CreatedAt)
		}
		return all[i].ID > all[k].ID
	})
	if len(all) > jobListMax {
		all = all[:jobListMax]
	}
	out := make([]jobRecord, 0, len(all))
	for _, j := range all {
		out = append(out, j.record())
	}
	return out
}

// runJob executes fn on a goroutine, wiring its logf into the job ring and
// persisting every status transition. A failed job keeps the partial result
// its fn returned (e.g. the collision payload: path + reason).
func (t *jobTable) run(j *job, fn func(logf func(string, ...any)) (any, error)) {
	go func() {
		t.setStatus(j, jobRunning, "")
		res, err := fn(func(format string, args ...any) { t.addLogf(j, format, args...) })
		if err != nil {
			if res != nil {
				t.setResult(j, res)
			}
			t.setStatus(j, jobFailed, err.Error())
			return
		}
		t.setResult(j, res)
		t.setStatus(j, jobDone, "")
	}()
}

// persist writes the job's record to <dir>/<id>.json. Best effort: a failed
// state write must not fail the job (the in-memory record stays the truth
// for the live process).
func (t *jobTable) persist(j *job) {
	if t.dir == "" {
		return
	}
	b, err := json.Marshal(j.record())
	if err != nil {
		return
	}
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(t.dir, j.ID+".json"), b, 0o644)
}

// jobIDSeq parses the trailing "-<seq>" of a job id ("job-<unix>-<seq>");
// 0 when the id does not carry one.
func jobIDSeq(id string) int {
	i := strings.LastIndex(id, "-")
	if i < 0 {
		return 0
	}
	n := 0
	for _, c := range id[i+1:] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// slugPackName derives a kebab-case pack directory name from free text (the
// interview description fallback when the surveyor's answers carry no
// domain.name). Conforms to the generated-pack name rule
// (^[a-z][a-z0-9]*(-[a-z0-9]+)*$): lowercase, non-alphanumerics collapse to
// single hyphens, must start with a letter, bounded length. Never empty.
func slugPackName(s string) string {
	const maxLen = 48
	low := strings.ToLower(s)
	var b strings.Builder
	lastHyphen := true // trims leading hyphens
	for _, r := range low {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		switch {
		case isLower || isDigit:
			b.WriteRune(r)
			lastHyphen = false
		case !lastHyphen:
			b.WriteByte('-')
			lastHyphen = true
		}
		if b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "interview-pack"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "pack-" + out
	}
	// A trailing truncation could re-expose a hyphen.
	return strings.Trim(out[:min(len(out), maxLen)], "-")
}

// paramBool reads a boolean param (present AND true).
func paramBool(params map[string]any, key string) bool {
	v, _ := params[key].(bool)
	return v
}
