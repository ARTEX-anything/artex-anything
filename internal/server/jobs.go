// jobs.go: the packs-page job seam (wizard / interview / verify from the
// UI). POST /api/jobs runs the corresponding library call in a goroutine;
// GET /api/jobs lists persisted jobs (newest first) and GET /api/jobs/:id
// reports status, a log tail, and the result. Job state persists under
// <DataDir>/jobs/<id>.json (jobs_store.go), so history survives a refresh
// and a server restart; boot orphans are marked failed.
//
// NOTE on verify: cmd/verify-pack is package main, so its levels.go cannot
// be imported — these are thin re-implementations of L0 (structural) and L1
// (provers build) calling pack/wizard/provers directly. L2 (golden run) is
// intentionally absent: a golden run through the HTTP jobs table is a task,
// and tasks belong to the manager (POST /api/tasks).
package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"gopkg.in/yaml.v3"

	"github.com/artex-anything/artex-anything/engine/provers"
	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

// jobLogMax bounds the retained log tail per job.
const jobLogMax = 400

// Interview question queue (POST /api/jobs/:id/answers) constants.
const (
	// defaultAnswerTimeoutSeconds is how long a queued ask_user question
	// waits for a UI answer before it is marked abstained and the surveyor
	// defaults (the interview continues either way). Overridable per job via
	// the `answerTimeoutSeconds` param.
	defaultAnswerTimeoutSeconds = 900

	// questionPollInterval is how often the interview goroutine polls the
	// job's persisted questions for a UI answer (the POST route writes the
	// answer under the job mutex; no channel, so the poller can also honor
	// ctx cancellation and the timeout in one select).
	questionPollInterval = 500 * time.Millisecond

	// interviewCancelledReply is the ask_user reply when the interview's
	// context is cancelled while a question is pending: the surveyor
	// defaults and notes the assumption (NOT_AVAILABLE discipline).
	interviewCancelledReply = "NOT_AVAILABLE: interview cancelled — choose a sensible default yourself, " +
		"guided by the exemplars, and note the assumption in your final summary."

	// interviewTimeoutReply is the ask_user reply when no UI answer arrives
	// within the answer timeout: same abstain discipline as cancellation.
	interviewTimeoutReply = "NOT_AVAILABLE: no answer arrived within the answer timeout — choose a sensible default yourself, " +
		"guided by the exemplars, and note the assumption in your final summary."
)

// --- HTTP handlers ------------------------------------------------------------

func (s *Server) handleJobCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind   string         `json:"kind"`
		Params map[string]any `json:"params"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Params == nil {
		body.Params = map[string]any{}
	}
	var j *job
	switch body.Kind {
	case "wizard":
		j = s.createWizardJob(body.Params)
	case "interview":
		j = s.createInterviewJob(body.Params)
	case "verify":
		j = s.createVerifyJob(body.Params)
	default:
		writeErr(w, http.StatusBadRequest, "unknown job kind (want wizard | interview | verify)")
		return
	}
	s.logf("job %s (%s) created", j.ID, j.Kind)
	writeJSON(w, http.StatusAccepted, map[string]any{"id": j.ID, "kind": j.Kind, "status": j.Status})
}

// handleJobList serves the persisted job history, newest first — what lets
// the packs page find a job again after a refresh or a server restart.
func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.jobs.list()})
}

func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request) {
	j := s.jobs.get(r.PathValue("id"))
	if j == nil {
		writeErr(w, http.StatusNotFound, "unknown job")
		return
	}
	writeJSON(w, http.StatusOK, j.record())
}

// handleJobAnswer answers one pending interview question: POST
// /api/jobs/{id}/answers, body {"index":N,"answer":"text"} (JWT-gated like
// every route). The entry flips to answered (answered_at now) and persists;
// the interview goroutine polls the persisted questions and proceeds with
// the answer. 404 unknown job; 409 no pending question with that index
// (unknown index, already answered, or already abstained).
func (s *Server) handleJobAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Index  int    `json:"index"`
		Answer string `json:"answer"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Answer) == "" {
		// An empty answer is never recorded: questions abstain via the
		// answer timeout (or cancellation), never via a blank reply.
		writeErr(w, http.StatusBadRequest, "answer must not be empty")
		return
	}
	j := s.jobs.get(r.PathValue("id"))
	if j == nil {
		writeErr(w, http.StatusNotFound, "unknown job")
		return
	}
	q, ok := s.jobs.answerQuestion(j, body.Index, body.Answer)
	if !ok {
		writeErr(w, http.StatusConflict, "no pending question with that index")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}

// paramString reads a string param.
func paramString(params map[string]any, key string) string {
	if v, ok := params[key].(string); ok {
		return v
	}
	return ""
}

// paramInt reads an integer param (JSON numbers decode as float64).
func paramInt(params map[string]any, key string, def int) int {
	if f, ok := params[key].(float64); ok {
		return int(f)
	}
	return def
}

// packOutDir is where a wizard/interview job writes its pack: under the
// configured PacksDir (never the process cwd — a generated pack must land
// where the packs page lists it).
func (s *Server) packOutDir(name string) string {
	return filepath.Join(s.deps.PacksDir, name)
}

// createWizardJob parses an answers YAML string → Generate → ValidatePack.
func (s *Server) createWizardJob(params map[string]any) *job {
	yamlStr := paramString(params, "answers")
	j := s.jobs.create("wizard", params)
	s.jobs.run(j, func(logf func(string, ...any)) (any, error) {
		var a wizard.Answers
		if err := yaml.Unmarshal([]byte(yamlStr), &a); err != nil {
			return nil, fmt.Errorf("parsing answers YAML: %w", err)
		}
		if a.APIVersion == "" {
			a.APIVersion = wizard.SurveyAPIVersion
		}
		if problems := wizard.ValidateAnswers(&a); len(problems) > 0 {
			return map[string]any{"stage": "validate_answers", "problems": problems},
				fmt.Errorf("answers failed validation (%d problems)", len(problems))
		}
		logf("answers valid (domain %s)", a.Domain.Name)
		return s.generateFromAnswers(j, &a, params, logf)
	})
	return j
}

// createInterviewJob runs the surveyor (provider needed) and generates +
// validates from the produced answers. The provider is the real shared
// backend (engine.ProviderFromEnv(model) in production wiring —
// manager.Provider), so the interview consumes API-key env vars exactly like
// a task run; the survey's transcript (ask_user questions and all) streams
// into the job log.
//
// ask_user is backed by the job's persisted questions queue: each question
// is appended to the job record (the UI polls GET /api/jobs/:id), then the
// surveyor blocks while the waiter polls for a POST /api/jobs/:id/answers.
// A UI answer is returned to the surveyor verbatim; the answer timeout (the
// `answerTimeoutSeconds` param, default defaultAnswerTimeoutSeconds) or a
// cancelled context abstains instead — the entry is marked abstained, the
// surveyor receives a NOT_AVAILABLE reply, and it defaults for itself.
func (s *Server) createInterviewJob(params map[string]any) *job {
	description := paramString(params, "description")
	j := s.jobs.create("interview", params)
	answerTimeout := time.Duration(paramInt(params, "answerTimeoutSeconds", defaultAnswerTimeoutSeconds)) * time.Second
	if answerTimeout <= 0 {
		answerTimeout = defaultAnswerTimeoutSeconds * time.Second
	}
	s.jobs.run(j, func(logf func(string, ...any)) (any, error) {
		prov, err := s.mgr.Provider()
		if err != nil {
			return nil, fmt.Errorf("building provider: %w", err)
		}
		sv := wizard.NewSurveyor(prov, wizard.WithModel(s.deps.Model))
		tr := &surveyTranscript{}
		// Background ctx: jobs outlive requests (see the rctx note below).
		// Nothing cancels it today — the abstain-on-cancel branch exists for
		// a future per-job cancel API; the answer timeout abstains today.
		ctx := context.Background()
		logf("interview starting (questions answerable from the UI; answer timeout %s)", answerTimeout)
		answer := func(question string, asks, maxRounds int) string {
			// Persist the pending question (the surveyor has already
			// narrated it to tr, including the why-it-matters line) and
			// journal it to the log so the transcript is complete without
			// the structured view.
			s.jobs.appendQuestion(j, jobQuestion{
				Index:    asks,
				Question: question,
				Why:      tr.lastWhy(),
				Status:   questionPending,
			})
			logf("question %d/%d: %s", asks, maxRounds, question)
			reply := s.awaitJobAnswer(ctx, j, asks, answerTimeout, logf)
			logf("answer to question %d: %s", asks, reply)
			return reply
		}
		a, err := sv.Survey(ctx, wizard.SurveyIO{Out: tr, Answer: answer}, description)
		for _, line := range strings.Split(strings.TrimRight(tr.text(), "\n"), "\n") {
			if line != "" {
				logf("%s", line)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("interview: %w", err)
		}
		return s.generateFromAnswers(j, a, params, logf)
	})
	return j
}

// awaitJobAnswer blocks until question `index` on job j is answered through
// the POST route (the waiter polls the persisted entry every
// questionPollInterval), the answer timeout elapses, or ctx is done. The
// returned string is the ask_user reply — "" is never returned: timeout and
// cancellation return an abstain reply the surveyor defaults on, and the
// persisted entry is marked abstained to match.
func (s *Server) awaitJobAnswer(ctx context.Context, j *job, index int, timeout time.Duration, logf func(string, ...any)) string {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(questionPollInterval)
	defer ticker.Stop()
	for {
		if answer, ok := s.jobs.answerOf(j, index); ok {
			if strings.TrimSpace(answer) == "" {
				// Defensive: the route 400s empty answers, so a blank stored
				// answer can only appear by hand-editing the state file —
				// abstain, exactly like the SurveyIO seam would.
				s.jobs.abstainQuestion(j, index)
				logf("question %d abstained: empty answer", index)
				return interviewTimeoutReply
			}
			return answer
		}
		select {
		case <-ctx.Done():
			s.jobs.abstainQuestion(j, index)
			logf("question %d abstained: interview cancelled", index)
			return interviewCancelledReply
		case <-timer.C:
			s.jobs.abstainQuestion(j, index)
			logf("question %d abstained: no answer within %s; the surveyor will default", index, timeout)
			return interviewTimeoutReply
		case <-ticker.C:
		}
	}
}

// surveyTranscript is the interview's SurveyIO.Out: it retains the full
// transcript (drained into the job log when Survey returns) and captures the
// most recent "why it matters" line the surveyor narrates before each queued
// ask_user — SurveyIO.Answer's signature does not carry the why, so the
// job's structured question entry grabs it from here.
type surveyTranscript struct {
	mu   sync.Mutex
	all  strings.Builder
	line []byte // partial (newline-terminated) line buffer
	why  string // most recent "why it matters: …" line
}

func (t *surveyTranscript) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.all.Write(p)
	t.line = append(t.line, p...)
	for {
		i := bytes.IndexByte(t.line, '\n')
		if i < 0 {
			break
		}
		line := string(t.line[:i])
		t.line = t.line[i+1:]
		if why, ok := strings.CutPrefix(line, "why it matters: "); ok {
			t.why = strings.TrimSpace(why)
		}
	}
	t.mu.Unlock()
	return len(p), nil
}

// text is the full transcript so far.
func (t *surveyTranscript) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.all.String()
}

// lastWhy is the most recent why-it-matters line narrated to Out ("" before
// the first question or when the surveyor omitted it).
func (t *surveyTranscript) lastWhy() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.why
}

// generateFromAnswers is the shared wizard/interview generation tail: pick
// the target dir under PacksDir, honor the overwrite contract, generate, and
// validate. The pack name comes from the answers' domain.name; an interview
// whose surveyor returned an empty name falls back to a slug of the
// description. Result shape (the contract):
// {"packName","packDir","validation":{"pass","problems"}} (plus "pack"/"dir"
// back-compat aliases).
func (s *Server) generateFromAnswers(j *job, a *wizard.Answers, params map[string]any, logf func(string, ...any)) (any, error) {
	name := a.Domain.Name
	if name == "" {
		name = slugPackName(paramString(params, "description"))
		logf("answers carry no domain.name; deriving pack name from the description: %s", name)
		a.Domain.Name = name
	}
	outDir := s.packOutDir(name)

	// Overwrite contract: regeneration is allowed ONLY when the target is a
	// wizard-generated directory (the .generated-by-wizard marker) AND the
	// request explicitly passed overwrite:true. Anything else that already
	// exists fails the job with the path and the reason — never a clobber.
	overwrite := paramBool(params, "overwrite")
	marked := wizard.IsWizardMarked(outDir)
	if !overwrite {
		if entries, err := os.ReadDir(outDir); err == nil && len(entries) > 0 {
			reason := "target directory already exists"
			if marked {
				reason = "target directory is wizard-generated; pass overwrite:true to regenerate it"
			}
			logf("generation refused: %s (%s)", outDir, reason)
			return map[string]any{
				"stage": "generate", "pack": name, "dir": outDir,
				"packName": name, "packDir": outDir, "reason": reason,
			}, fmt.Errorf("generation refused: %s (%s)", outDir, reason)
		}
	} else if !marked {
		logf("generation refused: overwrite requested but %s is not wizard-generated", outDir)
		return map[string]any{
			"stage": "generate", "pack": name, "dir": outDir,
			"packName": name, "packDir": outDir,
			"reason": "overwrite requested but the target directory is not wizard-generated (no " + wizard.MarkerFileName + " marker)",
		}, fmt.Errorf("overwrite requested but %s is not wizard-generated; refusing to overwrite human work", outDir)
	}

	opts := []wizard.Option{}
	if overwrite && marked {
		opts = append(opts, wizard.AllowRegenerate())
		logf("regenerating wizard-generated pack at %s (overwrite)", outDir)
	}
	if err := wizard.GenerateWith(a, outDir, opts...); err != nil {
		return nil, fmt.Errorf("generating pack: %w", err)
	}
	logf("pack generated at %s", outDir)
	problems := s.validateGeneratedPack(outDir, logf)
	return map[string]any{
		"pack": name, "dir": outDir, // back-compat aliases
		"packName":   name,
		"packDir":    outDir,
		"validation": map[string]any{"pass": len(problems) == 0, "problems": problems},
	}, nil
}

// rctx is intentionally gone; the interview uses context.Background.

// validateGeneratedPack runs the packfest validation and logs the verdict.
func (s *Server) validateGeneratedPack(outDir string, logf func(string, ...any)) []string {
	if err := pack.ValidatePack(outDir); err != nil {
		logf("validation FAILED: %v", err)
		return []string{err.Error()}
	}
	logf("validation passed")
	return nil
}

// createVerifyJob runs the thin verify L0/L1 gate over a pack in PacksDir.
// The `pack` param is a pack reference — pack.yaml `name` (canonical, what
// the UI sends from the packs list) or bundle directory name — resolved
// through the manager's resolver.
func (s *Server) createVerifyJob(params map[string]any) *job {
	packName := paramString(params, "pack")
	level := paramInt(params, "level", 1)
	if level < 0 {
		level = 0
	}
	if level > 1 {
		level = 1 // L2 is a manager task, not a job (see the package note)
	}
	j := s.jobs.create("verify", params)
	s.jobs.run(j, func(logf func(string, ...any)) (any, error) {
		// Resolve first: an unknown ref is a problems-listing verdict (job
		// done, pass=false), not a job error — the packs page surfaces it.
		p, packDir, err := s.mgr.ResolvePack(packName)
		if err != nil {
			logf("pack resolution failed: %v", err)
			return map[string]any{
				"pack": packName, "level": level, "pass": false,
				"level_reached": 0, "problems": []string{err.Error()},
			}, nil
		}
		logf("verify L0 (structural): %s", packDir)
		problems := s.verifyL0(packDir, logf)
		reached := 0
		if len(problems) == 0 {
			reached = 0 // L0 itself passed
			if level >= 1 {
				logf("verify L1 (provers build)")
				l1 := s.verifyL1(packDir, logf)
				if len(l1) == 0 {
					reached = 1
				}
				problems = append(problems, l1...)
			}
		}
		pass := len(problems) == 0
		logf("verify verdict: pass=%t level_reached=%d", pass, reached)
		return map[string]any{
			"pack": p.Name, "level": level, "pass": pass,
			"level_reached": reached, "problems": problems,
		}, nil
	})
	return j
}

// verifyL0 — pack.Load + Validate + role tool-resolution spot checks (the
// L0 core of cmd/verify-pack, minus the CLI binary's presentation).
func (s *Server) verifyL0(packDir string, logf func(string, ...any)) []string {
	var problems []string
	if err := pack.ValidatePack(packDir); err != nil {
		return []string{err.Error()}
	}
	logf("pack.yaml loads and validates")
	p, err := pack.Load(packDir)
	if err != nil {
		return []string{err.Error()}
	}

	// Role tools must resolve to a graph tool, a pack tool, or a norma
	// default (unresolved role.Tools entries would leave the role mute).
	allowed := map[string]bool{}
	for _, t := range tool.DefaultTools() {
		allowed[t.Name()] = true
	}
	// Graph tool names: the single source is pack.ReservedEngineTools (the
	// validate.go list graphtools' registrations are pinned against) — never
	// a local copy.
	for _, name := range pack.ReservedEngineTools {
		allowed[name] = true
	}
	for _, ts := range p.Tools {
		allowed[ts.Name] = true
	}
	for _, role := range p.Roles {
		for _, tn := range role.Tools {
			if !allowed[tn] {
				problems = append(problems, fmt.Sprintf("role %q: tool %q resolves to nothing (no graph tool, pack tool, or default by that name)", role.Key, tn))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

// verifyL1 — every builtin-kind prover must construct in a provers.Registry
// (provider injected; kind judge needs it); command/test-parser provers
// carry a non-empty Command and an existing Workdir; stub kinds (manual,
// scheduled, custom) downgrade to warnings the engine filters anyway.
func (s *Server) verifyL1(packDir string, logf func(string, ...any)) []string {
	var problems []string
	p, err := pack.Load(packDir)
	if err != nil {
		return []string{err.Error()}
	}
	prov, err := s.mgr.Provider()
	if err != nil {
		return []string{"LLM provider unavailable: " + err.Error()}
	}
	artifacts := filepath.Join(os.TempDir(), "artex-verify-job")
	_ = os.MkdirAll(artifacts, 0o755)

	buildable := make([]pack.ProverSpec, 0, len(p.Provers))
	for _, sp := range p.Provers {
		switch sp.Kind {
		case "command", "test-parser", "judge":
			buildable = append(buildable, sp)
			if sp.Kind != "judge" && len(sp.Command) == 0 {
				problems = append(problems, fmt.Sprintf("prover %q (kind %s): empty Command", sp.Name, sp.Kind))
			}
			if wd := proverWorkdir(packDir, sp.Workdir); wd != "" {
				if st, err := os.Stat(wd); err != nil || !st.IsDir() {
					problems = append(problems, fmt.Sprintf("prover %q: workdir %q does not exist", sp.Name, sp.Workdir))
				}
			}
		default:
			logf("prover %q (kind %s): stub kind — skipped (the engine filters it too)", sp.Name, sp.Kind)
		}
	}
	reg, err := provers.NewRegistry(buildable,
		provers.WithArtifactsDir(artifacts),
		provers.WithTimeout(10*time.Minute),
		provers.WithProvider(prov),
		provers.WithPackDir(packDir))
	if err != nil {
		problems = append(problems, "prover registry build: "+err.Error())
	} else {
		_ = reg
		logf("prover registry built (%d builtin provers)", len(buildable))
	}
	return problems
}

// proverWorkdir resolves a prover's workdir against the pack dir ("" = the
// pack dir itself, which L0 validated).
func proverWorkdir(packDir, wd string) string {
	if wd == "" {
		return packDir
	}
	return filepath.Join(packDir, filepath.FromSlash(wd))
}
