package wizard

// surveyor.go — Phase-4 agentic interview: an LLM surveyor that interviews
// the user (or works from a free-form description) and produces a validated
// *Answers — the same frozen schema the Phase-3 static wizard fills
// (answers.go). Downstream, wizard.Generate consumes it unchanged.
//
// Design (docs/design/00-domainpack.md §5, D14 — exemplar-grounded
// generation): the surveyor's doctrine embeds the question policy
// programmatically from Questions(), so prompt and CLI can never drift, and
// grounds it in the exemplar surveys (examples/surveys/*.yaml) rendered
// inline. The interview is a bounded agent session (norma agentcore) with
// exactly two tools:
//
//	ask_user      — one clarifying question (interactive: reads a reply from
//	                the reader; non-interactive: told to default for itself);
//	                hard-capped at MaxRounds calls. Not registered at all
//	                when MaxRounds is 0 — a zero budget means "do not
//	                interview", enforced by construction, not at runtime.
//	submit_answers — the whole survey document; run through ValidateAnswers,
//	                with the problem list returned to the model for
//	                self-correction (bounded correction rounds).
//
// The session ends ONLY via a valid submit_answers. Everything here is
// hermetic: Survey takes any llm.Provider, so tests drive it with a
// scripted fake (see surveyor_test.go, extending the engine/loop pattern).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"gopkg.in/yaml.v3"
)

// Interview budgets and discipline constants.
const (
	// DefaultMaxRounds caps ask_user calls per interview.
	DefaultMaxRounds = 12

	// MaxCorrectionRounds bounds submit_answers → ValidateAnswers problems →
	// resubmit cycles before the surveyor gives up.
	MaxCorrectionRounds = 3

	// nonInteractiveAskReply is the tool result ask_user returns when no user
	// is attached: the model must default for itself and own the assumption.
	nonInteractiveAskReply = "NOT_AVAILABLE: no user attached — choose a sensible default yourself, " +
		"guided by the exemplars, and note the assumption in your final summary."

	// userDisconnectedReply is the ask_user tool result when an interactive
	// user's input has ended (EOF mid-interview). The empty string must never
	// be surfaced as an answer — it would silently steer the session onto
	// defaults with nobody the wiser. The sentinel tells the surveyor to stop
	// asking, finish with defaults, and own every assumption.
	userDisconnectedReply = "USER_DISCONNECTED: the user's input ended (EOF) mid-interview — this is NOT an answer. " +
		"Stop asking questions, choose sensible defaults for everything unanswered, finish with submit_answers, " +
		"and note each assumed answer in your final summary."

	// defaultSeed is the session input when the caller passes no description
	// and a user is attached.
	defaultSeed = "Interview me for a domain pack."
)

// SurveyIO is the interview's human I/O. Interactive sessions read one line
// per ask_user from In and write questions (and assistant narration) to Out;
// non-interactive sessions only write.
//
// A non-nil Answer backs ask_user with a caller-owned reply queue (e.g. a UI
// answering a persisted question) instead of stdin. The queue takes
// precedence: when Answer is set, ask_user narrates the question to Out (so
// the transcript records it), then BLOCKS inside Answer until it returns the
// user's reply — Interactive and In are ignored (a queue-backed session may
// omit In and still carry no seed, like an interactive one). A reply that is
// empty after TrimSpace means the user abstained (the queue gave up): the
// empty string is NEVER surfaced as an answer — ask_user returns the
// nonInteractiveAskReply so the surveyor defaults for itself and notes the
// assumption.
type SurveyIO struct {
	In          io.Reader
	Out         io.Writer
	Interactive bool
	// Answer, when non-nil, supplies each ask_user reply from the caller's
	// queue and the call blocks until it returns. question is the asked
	// question; asks is the 1-based ask counter (matching the "[question
	// N/M]" narration just written to Out) and maxRounds the interview's
	// question budget. Nil (the default, e.g. cmd/artex/interview) keeps the
	// stdin / non-interactive behavior unchanged.
	Answer func(question string, asks, maxRounds int) string
}

// Surveyor interviews a user (or reads a description) into validated
// *Answers. Construct with NewSurveyor; one Surveyor may run many Survey
// sessions sequentially (state is per-Survey).
type Surveyor struct {
	provider      llm.Provider
	model         string
	maxRounds     int
	exemplarPaths []string
	// lastDisconnects mirrors surveyState.disconnects from the most recent
	// Survey call (sessions run sequentially on one Surveyor).
	lastDisconnects int
}

// SurveyorOption customizes a Surveyor.
type SurveyorOption func(*Surveyor)

// WithModel sets the model name recorded for the session (the provider
// remains the source of truth; this lands in the session for providers that
// read it from Options — mostly it documents intent).
func WithModel(model string) SurveyorOption {
	return func(s *Surveyor) { s.model = model }
}

// WithMaxRounds caps the number of ask_user calls an interview may make
// (hard budget; values below zero are clamped to zero). A zero budget does
// not register the ask_user tool at all: the surveyor chooses defaults for
// every unanswered field and completes via submit_answers. Default
// DefaultMaxRounds.
func WithMaxRounds(n int) SurveyorOption {
	return func(s *Surveyor) {
		if n < 0 {
			n = 0
		}
		s.maxRounds = n
	}
}

// WithExemplars sets the paths of exemplar survey YAML files rendered into
// the doctrine as few-shot grounding. Called with no paths (or never
// called), the surveyor resolves examples/surveys/*.yaml from the working
// directory (walking up to the repository root).
func WithExemplars(paths ...string) SurveyorOption {
	return func(s *Surveyor) { s.exemplarPaths = append([]string(nil), paths...) }
}

// NewSurveyor builds a surveyor over the given provider.
func NewSurveyor(p llm.Provider, opts ...SurveyorOption) *Surveyor {
	s := &Surveyor{provider: p, maxRounds: DefaultMaxRounds}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.exemplarPaths == nil {
		s.exemplarPaths = defaultExemplarPaths()
	}
	return s
}

// defaultExemplarPaths resolves the shipped exemplar surveys relative to the
// working directory, walking up so the binary works from any subdirectory of
// the repository. Returns nil when nothing is found (the doctrine is then
// generated without few-shot exemplars rather than failing).
func defaultExemplarPaths() []string {
	dir, err := os.Getwd()
	if err != nil {
		return nil
	}
	for i := 0; i < 8; i++ {
		matches, err := filepath.Glob(filepath.Join(dir, "examples", "surveys", "*.yaml"))
		if err == nil && len(matches) > 0 {
			sort.Strings(matches)
			return matches
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil
}

// ---------------------------------------------------------------------------
// Interview session state + Survey
// ---------------------------------------------------------------------------

// surveyState is one interview's mutable state, captured by the tool
// closures and reset at every Survey call.
type surveyState struct {
	in             *bufio.Reader
	asks           int
	askExceeded    bool
	invalidSubmits int
	disconnects    int // ask_user calls answered by EOF instead of a user
	answers        *Answers
	done           bool
}

// Survey runs the interview and returns validated answers. With an
// interactive SurveyIO the surveyor questions the user; otherwise it works
// from the seed description alone (seed is then required — the surveyor has
// nothing else to go on).
func (s *Surveyor) Survey(ctx context.Context, sio SurveyIO, seed string) (*Answers, error) {
	if s.provider == nil {
		return nil, errors.New("wizard: surveyor has no LLM provider")
	}
	if sio.Out == nil {
		return nil, errors.New("wizard: survey requires an output writer (SurveyIO.Out)")
	}
	queueBacked := sio.Answer != nil // the reply queue replaces stdin entirely
	if sio.Interactive && !queueBacked && sio.In == nil {
		return nil, errors.New("wizard: interactive survey requires an input reader (SurveyIO.In)")
	}
	if !sio.Interactive && !queueBacked && strings.TrimSpace(seed) == "" {
		return nil, errors.New("wizard: non-interactive survey requires a seed description")
	}

	st := &surveyState{}
	defer func() { s.lastDisconnects = st.disconnects }()
	if sio.Interactive {
		st.in = bufio.NewReader(sio.In)
	}

	sess := agentcore.NewSession(agentcore.Options{
		Provider:     s.provider,
		SystemPrompt: []string{s.SystemPrompt()},
		Tools:        s.sessionTools(sio, st),
		// The surveyor owns its tools and their safety (ask_user reads a
		// line; submit_answers only validates in memory) — bypass the
		// permission pipeline for both.
		PermissionMode:         permission.ModeBypass,
		DisableBackgroundTasks: true,
		MaxTurns:               s.maxRounds*2 + MaxCorrectionRounds + 6,
	})
	defer sess.Close()

	input := seed
	if strings.TrimSpace(input) == "" {
		input = defaultSeed
	}

	var finalText string
	for ev, err := range sess.Prompt(ctx, input) {
		if err != nil {
			return nil, fmt.Errorf("wizard: interview session: %w", err)
		}
		switch ev.Kind {
		case harness.KindText:
			// Narration goes to the user verbatim (interactive UX and the
			// non-interactive transcript alike).
			fmt.Fprint(sio.Out, ev.Text)
		case harness.KindToolResult:
			// Tool outcomes decide the session right here: a budget-busted
			// ask_user aborts the interview; a valid submit_answers is
			// terminal. Both stop the loop immediately rather than spending
			// another model turn (the harness loop honors an early
			// yield=false by stopping cleanly).
			if st.askExceeded {
				return nil, fmt.Errorf("wizard: interview exceeded the ask_user budget of %d questions; aborting", s.maxRounds)
			}
			if st.done {
				return s.finish(st)
			}
		case harness.KindResult:
			if ev.Terminal != nil {
				finalText = ev.Terminal.Text
				if ev.Terminal.Err != nil {
					return nil, fmt.Errorf("wizard: interview session failed: %v", ev.Terminal.Err)
				}
			}
		}
	}

	if st.done {
		return s.finish(st)
	}
	if st.askExceeded {
		return nil, fmt.Errorf("wizard: interview exceeded the ask_user budget of %d questions; aborting", s.maxRounds)
	}
	if st.invalidSubmits > MaxCorrectionRounds {
		return nil, fmt.Errorf("wizard: interview submitted invalid answers more than %d times; aborting", MaxCorrectionRounds)
	}
	return nil, fmt.Errorf("wizard: interview ended without submit_answers (final message: %q)",
		strings.TrimSpace(finalText))
}

// DisconnectCount reports how many ask_user calls in the most recent Survey
// hit end-of-input instead of a live user reply (interactive stdin that ran
// out mid-interview). Zero means every question got a real answer. Callers
// (cmd/interview) surface a nonzero count as "input ended early; defaults
// were assumed for N questions" so an EOF-truncated session is never
// mistaken for a fully answered one.
func (s *Surveyor) DisconnectCount() int { return s.lastDisconnects }

// finish applies the surveyor's derivations (SurveyAPIVersion stamping, the
// same defaulting SaveAnswers performs) and returns the accepted answers.
func (s *Surveyor) finish(st *surveyState) (*Answers, error) {
	a := st.answers
	if a.APIVersion == "" {
		a.APIVersion = SurveyAPIVersion
	}
	return a, nil
}

// ---------------------------------------------------------------------------
// Session tools
// ---------------------------------------------------------------------------

// toolErrorf is fmt.Sprintf for tool.Errorf (norma's Errorf takes a
// preformatted string).
func toolErrorf(format string, args ...any) tool.Result {
	return tool.Errorf(fmt.Sprintf(format, args...))
}

// sessionTools builds the surveyor's tools for one interview: ask_user
// (only when the question budget is positive) and submit_answers. With a
// zero budget the ask_user tool is not registered at all — budget
// exhaustion must be impossible by construction, not a runtime trip-wire —
// and the doctrine (SystemPrompt) tells the surveyor to pick defaults.
func (s *Surveyor) sessionTools(sio SurveyIO, st *surveyState) []tool.CoreTool {
	allow := func(context.Context, json.RawMessage, permission.Context) permission.Decision {
		return permission.Allowed()
	}
	readOnly := func(json.RawMessage) bool { return true }

	var tools []tool.CoreTool
	if s.maxRounds > 0 {
		tools = append(tools, s.buildAskUserTool(sio, st, allow, readOnly))
	}
	return append(tools, s.buildSubmitAnswersTool(allow, readOnly, st))
}

// buildAskUserTool constructs the ask_user tool (one clarifying question
// per call, hard-capped at maxRounds).
func (s *Surveyor) buildAskUserTool(sio SurveyIO, st *surveyState,
	allow func(context.Context, json.RawMessage, permission.Context) permission.Decision,
	readOnly func(json.RawMessage) bool,
) tool.CoreTool {
	return tool.Build(tool.Spec{
		Name: "ask_user",
		Description: "Ask the human user ONE clarifying question about the domain being surveyed. " +
			"Use it only for answers that change the generated pack (identity, provers, tools, guards). " +
			"Batch related sub-questions into one ask_user whenever possible. " +
			"A result of NOT_AVAILABLE or USER_DISCONNECTED is not an answer: no live user input is " +
			"coming, so default for yourself and note the assumption.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"question": map[string]any{
					"type": "string",
					"description": "The question, phrased so a short free-text answer is enough. " +
						"Offer the default you will assume if the user cannot answer.",
				},
				"why_it_matters": map[string]any{
					"type":        "string",
					"description": "One line: which survey field this fills and what breaks if it is wrong.",
				},
			},
			"required": []any{"question"},
		},
		ReadOnly:    readOnly,
		Permissions: allow,
		Run: func(_ context.Context, input json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var q struct {
				Question string `json:"question"`
				Why      string `json:"why_it_matters"`
			}
			if err := json.Unmarshal(input, &q); err != nil {
				return tool.Errorf("ask_user: " + err.Error()), nil
			}
			if strings.TrimSpace(q.Question) == "" {
				return tool.Errorf("ask_user: question must not be empty"), nil
			}
			st.asks++
			if st.asks > s.maxRounds {
				st.askExceeded = true
				return toolErrorf("ask_user budget exhausted: the hard cap of %d questions is used up; "+
					"stop asking and finish with submit_answers using your best-supported values", s.maxRounds), nil
			}
			if sio.Answer != nil {
				// Queue-backed ask (SurveyIO.Answer): the narration still goes
				// to Out so the transcript records the question, then the call
				// BLOCKS on the queue until a reply arrives. Interactive is
				// ignored when Answer is set — the queue takes precedence.
				fmt.Fprintf(sio.Out, "\n[question %d/%d] %s\n", st.asks, s.maxRounds, q.Question)
				if strings.TrimSpace(q.Why) != "" {
					fmt.Fprintf(sio.Out, "why it matters: %s\n", q.Why)
				}
				reply := strings.TrimSpace(sio.Answer(q.Question, st.asks, s.maxRounds))
				if reply == "" {
					// An empty queued reply is an abstention, never an answer:
					// hand back the not-available sentinel so the surveyor
					// defaults for itself and notes the assumption.
					return tool.Text(nonInteractiveAskReply), nil
				}
				return tool.Text(reply), nil
			}
			if !sio.Interactive {
				return tool.Text(nonInteractiveAskReply), nil
			}
			fmt.Fprintf(sio.Out, "\n[question %d/%d] %s\n", st.asks, s.maxRounds, q.Question)
			if strings.TrimSpace(q.Why) != "" {
				fmt.Fprintf(sio.Out, "why it matters: %s\n", q.Why)
			}
			fmt.Fprint(sio.Out, "> ")
			line, rerr := st.in.ReadString('\n')
			if reply := strings.TrimSpace(line); reply != "" {
				// A reply (even one missing its trailing newline before EOF)
				// is an answer.
				if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
					st.disconnects++
				}
				return tool.Text(reply), nil
			}
			switch {
			case rerr == nil:
				// Interactive blank line: hand the empty reply back, as before.
				return tool.Text(""), nil
			case errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF):
				// Input exhausted: NEVER surface "" as an answer — tell the
				// surveyor the user is gone so it finishes with defaults.
				st.disconnects++
				return tool.Text(userDisconnectedReply), nil
			default:
				return toolErrorf("ask_user: reading reply: %v", rerr), nil
			}
		},
	})
}

// buildSubmitAnswersTool constructs the submit_answers tool: the whole
// survey document, validated immediately, problems fed back for bounded
// self-correction, a valid submission terminal.
func (s *Surveyor) buildSubmitAnswersTool(
	allow func(context.Context, json.RawMessage, permission.Context) permission.Decision,
	readOnly func(json.RawMessage) bool,
	st *surveyState,
) tool.CoreTool {
	return tool.Build(tool.Spec{
		Name: "submit_answers",
		Description: "Submit the complete survey document (the only way to finish the interview). " +
			"The answers are validated immediately: validation problems are returned to you to fix and resubmit; " +
			"a valid submission ends the interview.",
		Schema: answersInputSchema(),
		// The nested answers object is intentionally free-form at the JSON
		// Schema level (ValidateAnswers is the real validator); the schema
		// advertises the field names so the model cannot invent shapes.
		ReadOnly:    readOnly,
		Permissions: allow,
		Run: func(_ context.Context, input json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			if st.done {
				return tool.Text("OK (already accepted) — the interview is complete."), nil
			}
			var in struct {
				Answers json.RawMessage `json:"answers"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return s.rejectSubmit(st, fmt.Sprintf("input does not parse: %v; send {\"answers\": {...}}", err)), nil
			}
			if len(in.Answers) == 0 {
				return s.rejectSubmit(st, `the "answers" property is missing; send the whole survey document`), nil
			}
			var a Answers
			if err := json.Unmarshal(in.Answers, &a); err != nil {
				return s.rejectSubmit(st, "answers do not match the survey schema: "+err.Error()), nil
			}
			// SaveAnswers-style stamping, applied before validation so the
			// model never has to remember the apiVersion literal.
			if a.APIVersion == "" {
				a.APIVersion = SurveyAPIVersion
			}
			if problems := ValidateAnswers(&a); len(problems) > 0 {
				return s.rejectSubmit(st, "validation problems (fix every one and resubmit):\n- "+
					strings.Join(problems, "\n- ")), nil
			}
			st.answers = &a
			st.done = true
			return tool.Text("OK — answers accepted. The interview is complete; summarize your assumptions briefly and stop."), nil
		},
	})
}

// rejectSubmit records an invalid submission, enforces the correction-round
// budget, and returns the failure as the tool result for self-correction.
func (s *Surveyor) rejectSubmit(st *surveyState, problem string) tool.Result {
	st.invalidSubmits++
	if st.invalidSubmits > MaxCorrectionRounds {
		return toolErrorf("rejected: too many invalid submissions (%d); the interview is aborted", st.invalidSubmits)
	}
	return toolErrorf("INVALID submission (%d of %d allowed): %s", st.invalidSubmits, MaxCorrectionRounds, problem)
}

// ---------------------------------------------------------------------------
// submit_answers input schema — a hand-written literal mirroring the frozen
// Answers JSON tags. Kept in sync by TestSubmitSchemaMatchesAnswers (it
// round-trips a full Answers through the schema and checks every reflected
// json tag appears in it). Validation authority stays with ValidateAnswers.
// ---------------------------------------------------------------------------

func answersInputSchema() map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	strList := func(desc string) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "string"}}
	}
	boolish := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	intish := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	obj := func(desc string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "description": desc, "properties": props}
	}
	arr := func(desc string, items map[string]any) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": items}
	}

	field := func(desc string) map[string]any {
		return obj(desc, map[string]any{
			"name":        str("simple payload key, e.g. severity"),
			"type":        str("string | number | boolean"),
			"required":    boolish("agents must always fill it"),
			"description": str("one line: what the field records"),
		})
	}

	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"answers": obj("The complete survey document (see the exemplars and the question policy above).", map[string]any{
				"apiVersion": str("survey format version; omit it — stamped for you"),
				"domain": obj("Identity and framing of the domain.", map[string]any{
					"name":        str("kebab-case pack name, e.g. api-pentest"),
					"description": str("1-3 sentences: what does autonomous work look like here?"),
					"keywords":    strList("discovery tags"),
					"language":    str("en (default) | zh — language of the generated doctrine"),
				}),
				"entities": arr("Ground-truth entity types; at least one.", obj("One entity type.", map[string]any{
					"name":         str("lowercase identifier, e.g. file, symbol"),
					"label":        str("human name, e.g. \"Source file\""),
					"description":  str("one line: what is one instance of this?"),
					"dedupKey":     strList("payload fields whose tuple uniquely identifies one instance; empty ONLY with softIdentity"),
					"softIdentity": boolish("advisory dedup for fuzzy-natural entities (segments, defect instances)"),
					"parents":      strList("entity types an instance can belong to; must be declared"),
				})),
				"finding": obj("Finding node payload extras beyond the always-present title.", map[string]any{
					"extraFields": arr("structured extras, e.g. severity, artifact", field("one payload field")),
				}),
				"goal": obj("Goal template + default prover: how a goal is objectively proven met.", map[string]any{
					"autoProve":  boolish("engine verifies as soon as evidence is linked (default true)"),
					"proverKind": str("command | test-parser | judge | manual"),
					"proverName": str("omit to derive from the kind"),
					"command":    strList("argv run from the pack root; MUST exit nonzero when the work is bad, zero when good"),
					"format":     str("test-parser only: go-test-json | junit"),
					"passWhen":   str("command only: exitZero"),
					"baseline":   boolish("test-parser only: diff vs a baseline run (fail-to-pass)"),
				}),
				"tools": arr("CLI commands agents may run autonomously; omit the list if none are safe.", obj("One pack tool.", map[string]any{
					"name":         str("identifier agents call it by, e.g. run_tests"),
					"description":  str("when should an agent reach for this tool?"),
					"command":      strList("argv, e.g. [\"go\",\"test\",\"-json\",\"./...\"]"),
					"roles":        strList("subset of planner|worker|main"),
					"outputFormat": str("text (default) | go-test-json | junit | json"),
					"timeoutSec":   intish("seconds; omit for the engine default"),
				})),
				"guard": obj("Command guard seeds over Bash input.", map[string]any{
					"denyPatterns": strList("regexes agents must NEVER match (destructive ops of this domain)"),
					"askPatterns":  strList("regexes that require a human decision first (e.g. network egress)"),
				}),
				"tuning": obj("Engine tuning; omit for defaults.", map[string]any{
					"workers":          intish("parallel intents (default 3)"),
					"debounceMs":       intish("planner wake debounce (default 800)"),
					"heartbeatSeconds": intish("planner heartbeat interval (default 600)"),
				}),
				"variables": arr("Pack configuration variables ({{var}}); omit if none.", obj("One variable.", map[string]any{
					"name":        str("SCREAMING_CASE, e.g. GITHUB_TOKEN"),
					"description": str("what breaks without it"),
					"secret":      boolish("environment-only, never persisted"),
					"required":    boolish("pack refuses to run without it"),
				})),
			}),
		},
		"required": []any{"answers"},
	}
}

// ---------------------------------------------------------------------------
// System prompt — the surveyor's doctrine.
// ---------------------------------------------------------------------------

// SystemPrompt renders the surveyor doctrine: role, the question policy
// distilled programmatically from Questions() (so prompt and CLI wizard can
// never drift), clarification discipline, domain probes, exemplars inline,
// and output discipline.
func (s *Surveyor) SystemPrompt() string {
	var b strings.Builder
	b.WriteString(`You are the domain-pack surveyor for ARTEX-anything, an autonomous multi-agent
engine. You interview a user (or work from a free-form description) and produce a
declarative SURVEY — a wizard.Answers document — from which the engine generates a
domain pack. That pack's dedup keys, provers, tools and guards decide whether the
resulting autonomous work is grounded in reality or silently wrong. You are the
quality gate: a vague survey generates a pack that proves nothing.
`)
	if s.maxRounds > 0 {
		fmt.Fprintf(&b, `
You have exactly two tools:
  - ask_user: ask the user one clarifying question (interactive) or learn that no
    user is attached and you must default for yourself (non-interactive).
    Hard budget for this interview: %d question(s) — when it is spent, stop
    asking and finish with your best-supported values.
  - submit_answers: submit the complete survey document. This is the ONLY way to
    finish. A valid submission ends the interview; validation problems come back
    to you to fix and resubmit.
`, s.maxRounds)
	} else {
		b.WriteString(`
You have exactly one tool:
  - submit_answers: submit the complete survey document. This is the ONLY way to
    finish. A valid submission ends the interview; validation problems come back
    to you to fix and resubmit.

This interview allows ZERO questions: no question tool exists in this session.
Choose the best-supported default for every field you would have asked about,
guided by the question policy and the exemplars below, and note each assumed
answer in your final summary.
`)
	}

	b.WriteString(`
## The question policy

Each line below is one field of the survey document, exactly as the static wizard
asks it: the field, its type, what it controls, and what good looks like. The
policy order is identity -> domain model -> goal/prover -> tools -> guard ->
tuning -> variables. Never invent fields beyond these.

`)
	for _, line := range questionPolicyLines() {
		b.WriteString(line)
		b.WriteString("\n")
	}

	if s.maxRounds > 0 {
		b.WriteString(`
## Clarification discipline

- Ask ONLY about answers that change generated artifacts: entity identity (dedupKey),
  the prover contract, tool commands and their safety, guard coverage. Everything
  else (tuning, keywords) defaults silently.
- Batch related sub-questions into ONE ask_user call ("what command proves the work,
  and what makes it fail loudly?" is one question, not two).
- Never ask what an exemplar below already answers by shape, or what a sensible
  default covers. Cap yourself: fewer, sharper questions.
- When no user is attached (ask_user returns NOT_AVAILABLE), pick the
  best-supported default yourself, guided by the exemplars, and say so in your
  final summary. Never leave a required field empty because you could not ask.
`)
	} else {
		b.WriteString(`
## Clarification discipline

- No questions are allowed in this interview. Fill every field from the
  question policy and the exemplars below; where reality is unknowable from
  the description, choose the conservative default and note the assumption.
- Never leave a required field empty because you could not ask: a default
  with a stated assumption always beats a blank.
`)
	}

	b.WriteString(`
## Domain probes — the questions that decide whether the pack works

- dedupKey realism: "What field uniquely identifies one <entity> in the real
  world?" A dedupKey becomes the uniqueness rule of the ground-truth graph; a
  wrong one silently merges or duplicates everything downstream. If instances are
  fuzzy-natural (audience segments, defect instances) there is no hard key:
  declare softIdentity instead of inventing a fake key.
- Prover exit-code contract: "What command fails NONZERO when the work is bad and
  exits zero when it is good?" stdout is evidence, not truth — the exit code is
  the verdict. Judgment-shaped goals ("good enough to act on") have no exit code:
  use proverKind judge. A prover that passes vacuously makes goal_met meaningless.
- Tool safety: "Which commands are safe to run with no human in the loop?" Never
  wire an external-effect action (publish, deploy, send) as a tool — the pack
  stops at the last safe step (draft, not publish). Prefer read-shaped commands.
- Guard coverage: "What are this domain's destructive operations?" Cover them as
  deny patterns (rm -rf, DROP TABLE, force-push); put anything that leaves the
  machine (curl, network egress) on ask — a human decision, not a silent block.
- softIdentity: use it for entities whose borders depend on taxonomy or judgment;
  everything else needs a real, agent-providable dedupKey.
`)
	exemplars := loadExemplars(s.exemplarPaths)

	b.WriteString(`
## Exemplars

`)
	// The exemplar count is stated from what actually loaded (never a
	// hardcoded "two"): exemplars are whatever examples/surveys/*.yaml ships
	// or the caller passes via WithExemplars.
	switch {
	case len(exemplars) == 0:
		b.WriteString("(No exemplar files were found in this deployment; rely on the policy above.)\n\n")
	case len(exemplars) == 1:
		b.WriteString(`One complete, validated survey follows. Match its shape, level of detail, and
conservatism — do not copy its content into unrelated domains.

`)
	default:
		fmt.Fprintf(&b, `%d complete, validated surveys follow. Match their shape, level of detail, and
conservatism — do not copy their content into unrelated domains.

`, len(exemplars))
	}
	for _, ex := range exemplars {
		b.WriteString("### Exemplar: " + ex.name + "\n\n```yaml\n")
		b.WriteString(strings.TrimRight(ex.body, "\n"))
		b.WriteString("\n```\n\n")
	}

	b.WriteString(`## Output discipline

- Finish ONLY via submit_answers, with the WHOLE document in one call.
- Never invent schema fields; every key must exist in the policy above or the
  exemplars.
- Every entity needs a dedupKey or softIdentity: true; every tool needs roles;
  every variable needs secret or required (there are no defaults in the schema).
- Write answers in English unless the user writes in Chinese (then set
  domain.language: zh and answer in Chinese).
- After a successful submit_answers, summarize the assumptions you made in one
  short message and stop.
`)
	return b.String()
}

// questionPolicyLines distills Questions() into doctrine lines: one per
// question (and per element question of the list loops), carrying the prompt,
// type, choices, default, requiredness, and help. Generated, never
// hand-maintained — this is what keeps the agentic interview and the CLI
// wizard on one policy.
func questionPolicyLines() []string {
	var lines []string
	describe := func(prefix, id, typ, prompt, help string, q Question) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%s- `%s` (%s): %s", prefix, id, typ, prompt)
		if len(q.Choices) > 0 {
			fmt.Fprintf(&b, " [one of: %s]", strings.Join(q.Choices, " | "))
		}
		// Scalar (and string-list) defaults render; composite defaults
		// (e.g. the starter entity list) do not — they are CLI flow
		// mechanics, not doctrine.
		switch d := q.Default.(type) {
		case string:
			fmt.Fprintf(&b, " [default: %s]", d)
		case int:
			fmt.Fprintf(&b, " [default: %d]", d)
		case bool:
			fmt.Fprintf(&b, " [default: %t]", d)
		case []string:
			fmt.Fprintf(&b, " [default: %s]", strings.Join(d, ", "))
		}
		if q.Required {
			b.WriteString(" [required]")
		}
		if help != "" {
			fmt.Fprintf(&b, " — %s", help)
		}
		return b.String()
	}
	for _, q := range Questions() {
		lines = append(lines, describe("", q.ID, q.Type, q.Prompt, q.Help, q))
		for _, f := range q.Fields {
			lines = append(lines, describe("  ", q.ID+"."+f.ID, f.Type, f.Prompt, f.Help, f))
		}
	}
	return lines
}

// exemplarDoc is one exemplar survey loaded for prompt grounding.
type exemplarDoc struct {
	name string // base file name, e.g. content-marketing.yaml
	body string // raw YAML text
}

// loadExemplars reads the exemplar files; a file that cannot be read or does
// not parse as a survey is skipped, not fatal (grounding degrades, the
// interview still runs on the policy).
func loadExemplars(paths []string) []exemplarDoc {
	var out []exemplarDoc
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var probe Answers
		if err := yaml.Unmarshal(raw, &probe); err != nil {
			continue
		}
		out = append(out, exemplarDoc{name: filepath.Base(p), body: string(raw)})
	}
	return out
}
