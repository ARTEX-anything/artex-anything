package wizard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"gopkg.in/yaml.v3"

	"github.com/artex-anything/artex-anything/engine/provers"
	"github.com/artex-anything/artex-anything/pack"
)

// Scripted fake provider for the surveyor session — the engine/loop
// loop_test.go pattern extended to scripted TOOL CALLS: each scripted turn
// emits text and/or tool_use blocks, exactly what the norma harness consumes
// off the stream. All surveyor tests are hermetic (no network).

type fakeToolUse struct {
	name  string
	input string // JSON
}

type scriptTurn struct {
	text  string
	tools []fakeToolUse
}

// scriptedSurveyorProvider emits canned turns in order; past the end it
// repeats the last turn, so an unexpected extra model call never hangs a test.
type scriptedSurveyorProvider struct {
	mu    sync.Mutex
	turns []scriptTurn
	i     int
	calls int
}

func (p *scriptedSurveyorProvider) next() scriptTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.turns) == 0 {
		return scriptTurn{text: "NOOP"}
	}
	if p.i >= len(p.turns) {
		return p.turns[len(p.turns)-1]
	}
	t := p.turns[p.i]
	p.i++
	return t
}

func (p *scriptedSurveyorProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptedSurveyorProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		t := p.next()
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
			return
		}
		for j, tu := range t.tools {
			id := fmt.Sprintf("toolu_%d_%d", j, p.callCount())
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: id, ToolName: tu.name}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: tu.input}, nil) {
				return
			}
		}
		if t.text != "" {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: t.text}, nil) {
				return
			}
		}
		stop := "end_turn"
		if len(t.tools) > 0 {
			stop = "tool_use"
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *scriptedSurveyorProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	t := p.next()
	var blocks []llm.ContentBlock
	for j, tu := range t.tools {
		blocks = append(blocks, llm.ContentBlock{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("toolu_c%d_%d", j, p.callCount()),
			Name: tu.name, Input: json.RawMessage(tu.input),
		})
	}
	if t.text != "" {
		blocks = append(blocks, llm.TextBlock(t.text))
	}
	stop := "end_turn"
	if len(t.tools) > 0 {
		stop = "tool_use"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, stop, llm.Usage{}, nil
}

// --- fixtures -----------------------------------------------------------------

// surveyAnswers is a minimal but fully valid survey: kebab name, one real
// entity with a dedupKey, and a manual prover (no command required).
func surveyAnswers() Answers {
	return Answers{
		Domain: DomainAnswers{
			Name:        "bug-triage",
			Description: "Autonomous bug-report triage: read incoming reports, reproduce, and record verified diagnoses.",
			Keywords:    []string{"bugs", "triage"},
		},
		Entities: []EntityAnswers{{
			Name:     "bug_report",
			Label:    "Bug report",
			DedupKey: []string{"tracker", "report_id"},
		}},
		Goal: GoalAnswers{AutoProve: true, ProverKind: "manual"},
	}
}

func submitInput(t *testing.T, a Answers) string {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return `{"answers": ` + string(raw) + `}`
}

// submitInputOmittingNulls marshals the survey the way a surveyor model
// sends it: empty optional fields (the softIdentity entity's absent
// dedupKey, say) are OMITTED, not sent as JSON null — a Go nil slice
// marshals as null, but the exemplar YAMLs omit such fields and the
// submit_answers schema rejects explicit nulls outright.
func submitInputOmittingNulls(t *testing.T, a Answers) string {
	t.Helper()
	var doc struct {
		Answers map[string]any `json:"answers"`
	}
	if err := json.Unmarshal([]byte(submitInput(t, a)), &doc); err != nil {
		t.Fatal(err)
	}
	entities, _ := doc.Answers["entities"].([]any)
	for _, e := range entities {
		em, ok := e.(map[string]any)
		if !ok {
			continue
		}
		for k, v := range em {
			if v == nil {
				delete(em, k)
			}
		}
	}
	raw, err := json.Marshal(map[string]any{"answers": doc.Answers})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func surveyCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// --- (a) non-interactive: immediate valid submit -------------------------------

func TestSurveyNonInteractiveImmediateSubmit(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "Survey complete; no assumptions were needed."},
	}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{Out: io.Discard},
		"Survey a bug-triage domain from this description; do not ask anything.")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if ans.Domain.Name != "bug-triage" {
		t.Errorf("Domain.Name = %q, want bug-triage", ans.Domain.Name)
	}
	if ans.APIVersion != SurveyAPIVersion {
		t.Errorf("APIVersion = %q, want %q (stamped on accept)", ans.APIVersion, SurveyAPIVersion)
	}
	if problems := ValidateAnswers(ans); len(problems) > 0 {
		t.Errorf("returned answers invalid: %v", problems)
	}
	// Early stop on the accepted submit: the trailing text turn must never
	// be consumed.
	if got := prov.callCount(); got != 1 {
		t.Errorf("provider calls = %d, want 1 (submit is terminal)", got)
	}
}

// --- (b) interactive: ask_user -> user reply -> submit --------------------------

func TestSurveyInteractiveAskThenSubmit(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"What command proves a triage is good?","why_it_matters":"goal.command becomes the prover"}`,
		}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}

	var out strings.Builder
	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{
		In:          strings.NewReader("make check\n"),
		Out:         &out,
		Interactive: true,
	}, "")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if ans.Domain.Name != "bug-triage" {
		t.Errorf("Domain.Name = %q, want bug-triage", ans.Domain.Name)
	}
	// The question (and why it matters) reached the user.
	for _, want := range []string{"[question 1/12]", "What command proves a triage is good?", "why it matters"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("transcript missing %q; got:\n%s", want, out.String())
		}
	}
	if got := prov.callCount(); got != 2 {
		t.Errorf("provider calls = %d, want 2 (ask round + submit round)", got)
	}
}

// --- (c) invalid submit -> validation problems -> correction round --------------

func TestSurveySubmitCorrectionRound(t *testing.T) {
	ctx := surveyCtx(t)
	// First submit is semantically invalid: an entity with neither a
	// dedupKey nor softIdentity. ValidateAnswers must feed the problem list
	// back; the second submit is valid.
	bad := surveyAnswers()
	bad.Entities[0].DedupKey = nil
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, bad)}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "fixed"},
	}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{Out: io.Discard}, "seed description")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if problems := ValidateAnswers(ans); len(problems) > 0 {
		t.Errorf("final answers invalid: %v", problems)
	}
	if got := prov.callCount(); got != 2 {
		t.Errorf("provider calls = %d, want 2 (rejected submit + corrected submit)", got)
	}
}

// --- (d) ask_user budget exceeded -> error --------------------------------------

func TestSurveyAskBudgetExceeded(t *testing.T) {
	ctx := surveyCtx(t)
	ask := func(q string) scriptTurn {
		return scriptTurn{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"` + q + `","why_it_matters":"identity"}`,
		}}}
	}
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		ask("q1?"), ask("q2?"),
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}

	_, err := NewSurveyor(prov, WithMaxRounds(1)).
		Survey(ctx, SurveyIO{Out: io.Discard}, "seed description")
	if err == nil {
		t.Fatalf("Survey: err = nil, want ask-budget error")
	}
	if !strings.Contains(err.Error(), "ask_user budget") {
		t.Errorf("err = %v, want it to mention the ask_user budget", err)
	}
}

// --- (d2) zero question budget: no ask_user tool at all --------------------------

// TestSurveyZeroMaxRoundsOffersNoAskUser: a zero (or negative, clamped to
// zero) question budget is a real configuration — "do not interview, choose
// defaults" — not a runtime trip-wire. The ask_user tool must not exist in
// the session at all, the doctrine must not advertise it (the surveyor is
// told to pick defaults and note its assumptions), and the interview must
// complete via submit_answers alone. Regression: the surveyor used to
// compose an ask_user call, trip the zero cap, and abort the whole interview.
func TestSurveyZeroMaxRoundsOffersNoAskUser(t *testing.T) {
	for _, rounds := range []int{0, -3} {
		t.Run(fmt.Sprintf("rounds=%d", rounds), func(t *testing.T) {
			prov := &scriptedSurveyorProvider{turns: []scriptTurn{
				{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
				{text: "no questions were allowed; chose defaults and noted assumptions"},
			}}
			s := NewSurveyor(prov, WithMaxRounds(rounds))

			for _, tl := range s.sessionTools(SurveyIO{Out: io.Discard}, &surveyState{}) {
				if tl.Name() == "ask_user" {
					t.Errorf("ask_user offered with MaxRounds %d — a zero budget must not register the tool", rounds)
				}
			}
			if strings.Contains(s.SystemPrompt(), "ask_user") {
				t.Errorf("system prompt still advertises ask_user with MaxRounds %d", rounds)
			}

			var out strings.Builder
			ans, err := s.Survey(surveyCtx(t), SurveyIO{Out: &out},
				"Survey a bug-triage domain; no questions are allowed.")
			if err != nil {
				t.Fatalf("Survey: %v", err)
			}
			if problems := ValidateAnswers(ans); len(problems) > 0 {
				t.Errorf("answers invalid: %v", problems)
			}
			if got := prov.callCount(); got != 1 {
				t.Errorf("provider calls = %d, want 1 (submit is terminal; no ask round)", got)
			}
		})
	}
}

// --- (e) prompt grounding: policy lines + exemplars ------------------------------

func TestSystemPromptGroundsPolicyAndExemplars(t *testing.T) {
	prov := &scriptedSurveyorProvider{}
	s := NewSurveyor(prov) // default exemplars resolve from the repo layout
	sys := s.SystemPrompt()

	// Every question prompt of the policy (and every element prompt of the
	// list loops) is embedded — prompt and CLI wizard cannot drift.
	for _, q := range Questions() {
		if !strings.Contains(sys, q.Prompt) {
			t.Errorf("system prompt missing question policy prompt %q (%s)", q.Prompt, q.ID)
		}
		for _, f := range q.Fields {
			if !strings.Contains(sys, f.Prompt) {
				t.Errorf("system prompt missing element prompt %q (%s.%s)", f.Prompt, q.ID, f.ID)
			}
		}
	}
	// Every shipped exemplar is grounded inline — including repo-audit.yaml,
	// the audit-campaign exemplar interview runs for audit-style descriptions
	// ground on.
	for _, want := range []string{"content-marketing.yaml", "data-pipeline.yaml", "repo-audit.yaml"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing exemplar %q", want)
		}
	}
	// The exemplar count is stated from what actually loaded — never a
	// hardcoded "two" (regression: the doctrine used to say "Two complete,
	// validated surveys follow" while the exemplar set grew).
	if strings.Contains(sys, "Two complete") {
		t.Errorf("system prompt still hardcodes the exemplar count")
	}
	if !strings.Contains(sys, "complete, validated surveys follow") {
		t.Errorf("system prompt missing the exemplar count statement")
	}
	// The audit exemplar's body (its deterministic checker command) is
	// grounded, not just its file name.
	for _, want := range []string{"auditcheck", "softIdentity: true"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing repo-audit exemplar content %q", want)
		}
	}
	// Domain probes and the tool contract.
	for _, want := range []string{"ask_user", "submit_answers", "dedupKey realism", "NONZERO", "softIdentity", "deny"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
}

// --- (f) interactive EOF: input ends mid-interview ------------------------------

// The ask_user tool must never hand the model an empty string as if the user
// had answered: once stdin is exhausted (EOF), the tool result carries the
// USER_DISCONNECTED sentinel telling the surveyor to finish with defaults.
func TestAskUserToolEOFSentinel(t *testing.T) {
	prov := &scriptedSurveyorProvider{}
	s := NewSurveyor(prov)
	sio := SurveyIO{In: strings.NewReader("first real answer\n"), Out: io.Discard, Interactive: true}
	st := &surveyState{}
	st.in = bufio.NewReader(sio.In)

	var ask tool.CoreTool
	for _, tl := range s.sessionTools(sio, st) {
		if tl.Name() == "ask_user" {
			ask = tl
		}
	}
	if ask == nil {
		t.Fatal("session tools do not include ask_user")
	}
	call := func(q string) string {
		res, err := ask.Call(context.Background(), json.RawMessage(q), nil)
		if err != nil {
			t.Fatalf("ask_user call: %v", err)
		}
		return res.Flatten()
	}

	if got := call(`{"question":"q1?","why_it_matters":"identity"}`); got != "first real answer" {
		t.Fatalf("first reply = %q, want the user's line", got)
	}
	got := call(`{"question":"q2?","why_it_matters":"identity"}`)
	if got == "" {
		t.Fatal("ask_user returned the empty string as the user's answer after EOF")
	}
	if !strings.Contains(got, "USER_DISCONNECTED") {
		t.Fatalf("ask_user result after EOF must carry the USER_DISCONNECTED sentinel, got %q", got)
	}
}

// Survey-level: a scripted reader that yields one answer then EOF must not
// poison the session — the interview still completes deterministically (the
// sentinel steers the surveyor to defaults + submit), and DisconnectCount
// surfaces the truncation so the CLI can tell the user.
func TestSurveyEOFDisconnectCompletesDeterministically(t *testing.T) {
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "ask_user", input: `{"question":"What command proves a triage is good?","why_it_matters":"goal.command"}`}}},
		{tools: []fakeToolUse{{name: "ask_user", input: `{"question":"q2?","why_it_matters":"identity"}`}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "assumed defaults after USER_DISCONNECTED"},
	}}

	sv := NewSurveyor(prov)
	var out strings.Builder
	ans, err := sv.Survey(surveyCtx(t), SurveyIO{
		In:          strings.NewReader("make check\n"), // EOF after the first answer
		Out:         &out,
		Interactive: true,
	}, "")
	if err != nil {
		t.Fatalf("Survey must complete after a mid-interview EOF: %v", err)
	}
	if ans.Domain.Name != "bug-triage" {
		t.Errorf("Domain.Name = %q, want bug-triage", ans.Domain.Name)
	}
	// The disconnected ask (question 2) must not have been answered with "":
	// the sentinel reached the model, which reported assuming defaults.
	if !strings.Contains(out.String(), "[question 2/") {
		t.Errorf("second question never reached the transcript, got:\n%s", out.String())
	}
	if n := sv.DisconnectCount(); n != 1 {
		t.Errorf("DisconnectCount = %d, want 1 (the EOF'd ask_user)", n)
	}
	// Fresh survey resets the count.
	sv2 := NewSurveyor(prov)
	if n := sv2.DisconnectCount(); n != 0 {
		t.Errorf("fresh surveyor DisconnectCount = %d, want 0", n)
	}
}

// --- submit_answers schema stays in sync with the frozen Answers tags ----------

// jsonTagNames collects every json tag name reachable from a struct type
// (recursing through structs, slices, arrays, and maps of structs).
func jsonTagNames(t reflect.Type, seen map[reflect.Type]bool) map[string]bool {
	names := map[string]bool{}
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Ptr ||
		t.Kind() == reflect.Map {
		for name := range jsonTagNames(t.Elem(), seen) {
			names[name] = true
		}
		return names
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return names
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			names[name] = true
		}
		for n := range jsonTagNames(f.Type, seen) {
			names[n] = true
		}
	}
	return names
}

func TestSubmitSchemaMatchesAnswers(t *testing.T) {
	schema := answersInputSchema()

	// Every json tag of the frozen Answers schema is advertised.
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	for name := range jsonTagNames(reflect.TypeOf(Answers{}), map[reflect.Type]bool{}) {
		if !strings.Contains(string(schemaJSON), `"`+name+`"`) {
			t.Errorf("submit_answers schema does not mention Answers field %q", name)
		}
	}

	// A full Answers round-trips through the schema (tool-level validation),
	// and a bad shape is rejected.
	full := surveyAnswers()
	full.Finding = FindingAnswers{ExtraFields: []FieldAnswer{
		{Name: "severity", Type: "string", Required: true, Description: "impact"},
	}}
	full.Goal = GoalAnswers{AutoProve: true, ProverKind: "command",
		Command: []string{"make", "check"}, PassWhen: "exitZero"}
	full.Tools = []ToolAnswers{{
		Name: "run_tests", Command: []string{"go", "test", "./..."},
		Roles: []string{"worker"}, TimeoutSec: 120,
	}}
	full.Guard = GuardAnswers{DenyPatterns: []string{"rm -rf"}, AskPatterns: []string{"curl"}}
	full.Tuning = TuningAnswers{Workers: 2}
	full.Variables = []VariableAnswer{{Name: "TRACKER_TOKEN", Secret: true, Required: true}}
	raw, err := json.Marshal(map[string]any{"answers": full})
	if err != nil {
		t.Fatal(err)
	}
	if err := tool.ValidateInput(schema, raw); err != nil {
		t.Errorf("full Answers rejected by submit_answers schema: %v", err)
	}
	if err := tool.ValidateInput(schema, json.RawMessage(`{"answers": "not an object"}`)); err == nil {
		t.Errorf("schema accepted a string answers value")
	}
	if err := tool.ValidateInput(schema, json.RawMessage(`{}`)); err == nil {
		t.Errorf("schema accepted a missing answers property")
	}
}

// --- (g) audit exemplar: interview -> audit-shaped pack ---------------------------

// auditAnswers mirrors examples/surveys/repo-audit.yaml — the survey
// distillation of the shipped repo-audit pack (6-dimension parallel audit
// campaign, deterministic command-prover acceptance, read-mostly guard
// posture). Tests drive it through the interview path exactly as a real
// audit-style session would submit it.
func auditAnswers() Answers {
	return Answers{
		Domain: DomainAnswers{
			Name: "repo-audit",
			Description: "Autonomous repository audits: independent audit dimensions sweep the target " +
				"repository read-only, record findings anchored to file:line evidence, and assemble a " +
				"REPORT.md whose citations a checker verifies against the files on disk.",
			Keywords: []string{"audit", "code-review", "security", "evidence"},
		},
		Entities: []EntityAnswers{
			{Name: "repo", Label: "Target repository", DedupKey: []string{"root"}},
			{Name: "dimension", Label: "Audit dimension", DedupKey: []string{"name"}},
			{Name: "file", Label: "Source file", DedupKey: []string{"repo", "path"}, Parents: []string{"repo"}},
			{Name: "symbol", Label: "Symbol", DedupKey: []string{"file", "qualname"}, Parents: []string{"file"}},
			{Name: "dependency", Label: "Dependency", DedupKey: []string{"repo", "module"}, Parents: []string{"repo"}},
			// Fuzzy-natural: triage judgment decides whether two reports are
			// the same issue — advisory identity, never a fake key.
			{Name: "issue", Label: "Audit issue", Parents: []string{"file"}, SoftIdentity: true},
		},
		Finding: FindingAnswers{ExtraFields: []FieldAnswer{
			{Name: "file", Type: "string", Required: true, Description: "repo-relative evidence path"},
			{Name: "line", Type: "number", Required: true, Description: "1-based evidence line"},
			{Name: "severity", Type: "string", Description: "info|low|medium|high|critical"},
			{Name: "dimension", Type: "string", Description: "audit dimension slug"},
		}},
		Goal: GoalAnswers{
			// Deterministic acceptance: never a judge — the checker verifies
			// report structure and every file:line citation against disk.
			AutoProve:  true,
			ProverKind: "command",
			ProverName: "audit-check",
			Command:    []string{"go", "run", "github.com/artex-anything/artex-anything/examples/repo-audit/testdata/auditcheck"},
			PassWhen:   "exitZero",
		},
		Tools: []ToolAnswers{{
			Name:         "repo_packages",
			Description:  "List the target repository's Go packages (read-only inventory).",
			Command:      []string{"go", "list", "./..."},
			Roles:        []string{"worker", "planner"},
			OutputFormat: "text",
			TimeoutSec:   60,
		}},
		Guard: GuardAnswers{
			// Read-mostly posture: destructive writes, history mutation and
			// network egress are denied outright (offline mode).
			DenyPatterns: []string{`rm\s+-rf\s+/`, `git\s+(commit|push)`, `curl|wget`},
		},
		Tuning: TuningAnswers{Workers: 4, HeartbeatSeconds: 120},
	}
}

// TestSurveyAuditCampaignInterview: an audit-style interview ("audit this
// repo for X, Y, Z") — one clarifying question about the acceptance gate,
// then a repo-audit-shaped submit — must flow through Survey ->
// ValidateAnswers -> Generate -> pack.ValidatePack, and the generated pack
// must carry repo-audit's SHAPE (entity names/dedupKeys, finding payload
// required file+line, the audit-check command prover, deny-only Bash guard,
// repo_packages + run_prover tools) with an L1-plausible prover (the prover
// registry builds, mirroring verify-pack's level 1).
func TestSurveyAuditCampaignInterview(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"What command deterministically proves the audit report is complete (checker, report path)?","why_it_matters":"goal.command is the acceptance gate"}`,
		}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInputOmittingNulls(t, auditAnswers())}}},
		{text: "Audited dimensions, evidence anchors and the deterministic checker were grounded on the repo-audit exemplar."},
	}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{
		In:          strings.NewReader("go run ./testdata/auditcheck\n"),
		Out:         io.Discard,
		Interactive: true,
	}, "")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if problems := ValidateAnswers(ans); len(problems) > 0 {
		t.Fatalf("audit answers invalid: %v", problems)
	}

	dir := filepath.Join(t.TempDir(), "pack")
	if err := Generate(ans, dir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if err := pack.ValidatePack(dir); err != nil {
		t.Fatalf("ValidatePack: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "pack.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var p pack.Pack
	if err := yaml.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}

	if p.Name != "repo-audit" {
		t.Errorf("pack name = %q, want repo-audit", p.Name)
	}

	// Entities: the six repo-audit types, with the real keys hard and the
	// judgment-shaped one advisory.
	byName := map[string]pack.EntityType{}
	for _, e := range p.Domain.Entities {
		byName[e.Name] = e
	}
	for _, want := range []string{"repo", "dimension", "file", "symbol", "dependency", "issue"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("entity %q missing from generated pack", want)
		}
	}
	if got := byName["file"].DedupKey; !reflect.DeepEqual(got, []string{"repo", "path"}) {
		t.Errorf("file dedupKey = %v, want [repo path]", got)
	}
	if !byName["issue"].SoftIdentity {
		t.Errorf("issue entity must be softIdentity (audit issues are judgment-shaped)")
	}

	// Finding payload: evidence anchors are required alongside title.
	req, _ := p.Domain.Nodes.PayloadSchemas["finding"]["required"].([]any)
	var reqNames []string
	for _, r := range req {
		reqNames = append(reqNames, fmt.Sprint(r))
	}
	if !reflect.DeepEqual(reqNames, []string{"title", "file", "line"}) {
		t.Errorf("finding required = %v, want [title file line]", reqNames)
	}

	// Goal template + the one acceptance prover: deterministic, command kind.
	if got := p.Domain.Nodes.GoalTemplate.Prover; got != "audit-check" {
		t.Errorf("goalTemplate prover = %q, want audit-check", got)
	}
	if !p.Domain.Nodes.GoalTemplate.AutoProve {
		t.Errorf("goalTemplate autoProve = false, want true")
	}
	if len(p.Provers) != 1 {
		t.Fatalf("provers = %d entries, want exactly one (deterministic acceptance)", len(p.Provers))
	}
	pr := p.Provers[0]
	if pr.Name != "audit-check" || pr.Kind != "command" || pr.PassWhen != "exitZero" {
		t.Errorf("prover = %s/%s passWhen %s, want audit-check/command/exitZero", pr.Name, pr.Kind, pr.PassWhen)
	}
	if !reflect.DeepEqual(pr.Command, auditAnswers().Goal.Command) {
		t.Errorf("prover command = %v, want the auditcheck checker command", pr.Command)
	}

	// Tools: the read-only inventory tool plus the wizard's run_prover
	// wrapper carrying the same checker command.
	var repoPackages, runProver *pack.ToolSpec
	for i := range p.Tools {
		switch p.Tools[i].Name {
		case "repo_packages":
			repoPackages = &p.Tools[i]
		case "run_prover":
			runProver = &p.Tools[i]
		}
	}
	if repoPackages == nil || !reflect.DeepEqual(repoPackages.Command, []string{"go", "list", "./..."}) {
		t.Errorf("repo_packages tool missing or wrong command (tools: %v)", p.Tools)
	}
	if runProver == nil || !reflect.DeepEqual(runProver.Command, pr.Command) {
		t.Errorf("run_prover tool missing or not carrying the prover command")
	}

	// Guard: the read-mostly posture is deny-only rules over Bash.
	if len(p.Guard.Rules) != 3 {
		t.Fatalf("guard rules = %d, want 3 deny rules", len(p.Guard.Rules))
	}
	wantDenies := map[string]bool{`rm\s+-rf\s+/`: true, `git\s+(commit|push)`: true, `curl|wget`: true}
	for _, r := range p.Guard.Rules {
		if r.Action != "deny" || r.Match.Tool != "Bash" {
			t.Errorf("guard rule %+v: want action deny on tool Bash", r)
		}
		if !wantDenies[r.Match.Input] {
			t.Errorf("unexpected guard pattern %q", r.Match.Input)
		}
		delete(wantDenies, r.Match.Input)
	}
	if len(wantDenies) > 0 {
		t.Errorf("guard patterns missing: %v", wantDenies)
	}

	// Tuning: the parallel-dimension worker pool.
	if p.Tuning.Workers != 4 || p.Tuning.HeartbeatSeconds != 120 {
		t.Errorf("tuning = workers %d heartbeat %ds, want 4/120", p.Tuning.Workers, p.Tuning.HeartbeatSeconds)
	}

	// L1-level: the prover registry builds over the generated pack (the
	// cheap mirror of verify-pack's "provers build" gate; command provers
	// need no provider).
	if _, err := provers.NewRegistry(p.Provers, provers.WithPackDir(dir)); err != nil {
		t.Errorf("prover registry does not build (L1): %v", err)
	}
}

// TestSurveyExemplarsRoundTripThroughGenerator: every shipped exemplar
// survey (examples/surveys/*.yaml, repo-audit included) must stay a valid
// survey and generate a pack that passes pack.ValidatePack with a
// buildable prover registry — the fixtures the interview doctrine embeds
// can never rot.
func TestSurveyExemplarsRoundTripThroughGenerator(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve repo root")
	}
	surveyDir := filepath.Join(filepath.Dir(file), "..", "examples", "surveys")
	matches, err := filepath.Glob(filepath.Join(surveyDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) < 3 {
		t.Fatalf("expected at least 3 shipped exemplar surveys in %s, found %d", surveyDir, len(matches))
	}
	for _, path := range matches {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			a, err := LoadAnswers(path)
			if err != nil {
				t.Fatalf("LoadAnswers: %v", err)
			}
			dir := filepath.Join(t.TempDir(), "pack")
			if err := Generate(a, dir); err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if err := pack.ValidatePack(dir); err != nil {
				t.Fatalf("ValidatePack: %v", err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "pack.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			var p pack.Pack
			if err := yaml.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			// L1-level: the prover registry builds (judge provers get the
			// scripted fake, mirroring verify-pack's provider injection).
			if _, err := provers.NewRegistry(p.Provers,
				provers.WithPackDir(dir),
				provers.WithProvider(&scriptedSurveyorProvider{}),
			); err != nil {
				t.Errorf("prover registry does not build (L1): %v", err)
			}
		})
	}
}

// --- SurveyIO validation ---------------------------------------------------------

func TestSurveyRejectsBadIO(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{}
	s := NewSurveyor(prov)

	if _, err := s.Survey(ctx, SurveyIO{Out: nil}, "seed"); err == nil {
		t.Errorf("nil Out: err = nil, want error")
	}
	if _, err := s.Survey(ctx, SurveyIO{Out: io.Discard, Interactive: true}, "seed"); err == nil {
		t.Errorf("interactive with nil In: err = nil, want error")
	}
	if _, err := s.Survey(ctx, SurveyIO{Out: io.Discard}, "   "); err == nil {
		t.Errorf("non-interactive with blank seed: err = nil, want error")
	}
}

// --- (f) end-to-end: Survey -> Generate -> ValidatePack --------------------------

func TestSurveyGenerateValidatePack(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{Out: io.Discard},
		"Survey a bug-triage domain; the user is not available.")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	outDir := t.TempDir()
	if err := Generate(ans, outDir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if err := pack.ValidatePack(outDir); err != nil {
		t.Fatalf("ValidatePack: %v", err)
	}
}
