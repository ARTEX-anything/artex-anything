package wizard

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// runScript drives RunInteractive from a scripted stdin (one line per
// entry, exactly as a user would type them) and returns the answers plus
// the transcript.
func runScript(t *testing.T, lines ...string) (*Answers, string) {
	t.Helper()
	var out bytes.Buffer
	a, err := RunInteractive(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if err != nil {
		t.Fatalf("RunInteractive failed: %v\ntranscript:\n%s", err, out.String())
	}
	return a, out.String()
}

// answerBaseline is the typed free text every scripted session must supply
// (required questions without defaults). Everything else is "" (default).
func answerBaseline() []string {
	return []string{
		"demo-pack",                // domain.name
		"A demo domain for tests.", // domain.description
		"demo, testing",            // domain.keywords
	}
}

func TestRunInteractiveDefaultsAcceptedBlindly(t *testing.T) {
	lines := append(answerBaseline(),
		"",                       // domain.language -> en
		"",                       // entities -> starter entity default
		"",                       // finding.extraFields -> none
		"command",                // goal.proverKind
		"go, test, -json, ./...", // goal.command
		"",                       // goal.passWhen -> exitZero
		"",                       // goal.proverName -> empty (derived)
		"",                       // goal.autoProve -> true
		"",                       // tools -> none
		"",                       // guard.denyPatterns -> none
		"",                       // guard.askPatterns -> none
		"",                       // tuning.workers -> 3
		"",                       // tuning.debounceMs -> 800
		"",                       // tuning.heartbeatSeconds -> 600
		"",                       // variables -> none
		"y",                      // confirm
	)
	a, _ := runScript(t, lines...)

	if a.APIVersion != SurveyAPIVersion {
		t.Errorf("apiVersion = %q, want %q", a.APIVersion, SurveyAPIVersion)
	}
	if a.Domain.Name != "demo-pack" || a.Domain.Description != "A demo domain for tests." {
		t.Errorf("identity answers wrong: %+v", a.Domain)
	}
	if !reflect.DeepEqual(a.Domain.Keywords, []string{"demo", "testing"}) {
		t.Errorf("keywords = %#v", a.Domain.Keywords)
	}
	if a.Domain.Language != "en" {
		t.Errorf("language = %q, want en (default)", a.Domain.Language)
	}
	if len(a.Entities) != 1 || a.Entities[0].Name != "item" || !reflect.DeepEqual(a.Entities[0].DedupKey, []string{"name"}) {
		t.Errorf("starter entity not accepted by default: %+v", a.Entities)
	}
	if len(a.Finding.ExtraFields) != 0 {
		t.Errorf("extraFields = %+v, want none", a.Finding.ExtraFields)
	}
	if a.Goal.ProverKind != "command" {
		t.Errorf("proverKind = %q", a.Goal.ProverKind)
	}
	if !reflect.DeepEqual(a.Goal.Command, []string{"go", "test", "-json", "./..."}) {
		t.Errorf("command = %#v", a.Goal.Command)
	}
	if a.Goal.PassWhen != "exitZero" || a.Goal.AutoProve != true {
		t.Errorf("passWhen/autoProve = %q/%v", a.Goal.PassWhen, a.Goal.AutoProve)
	}
	if len(a.Tools) != 0 || len(a.Variables) != 0 {
		t.Errorf("tools/variables = %+v / %+v, want empty", a.Tools, a.Variables)
	}
	if a.Tuning.Workers != 3 || a.Tuning.DebounceMs != 800 || a.Tuning.HeartbeatSeconds != 600 {
		t.Errorf("tuning defaults not applied: %+v", a.Tuning)
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("default-accepted answers are invalid:\n%s", strings.Join(problems, "\n"))
	}
}

func TestRunInteractiveInvalidInputReasked(t *testing.T) {
	lines := []string{
		"Bad Name!", // invalid pack name
		"good-pack", // accepted
		"desc",      // description
		"?",         // keywords: help request prints help, re-asks
		"",          // keywords -> none
		"fr",        // invalid language
		"zh",        // accepted
		"",          // entities -> default
		"",          // extraFields -> none
		"magic",     // invalid prover kind
		"manual",    // accepted
		"",          // proverName
		"",          // autoProve -> true
		"",          // tools
		"",          // deny
		"",          // ask
		"abc",       // workers: not a number
		"0",         // workers: must be positive
		"",          // workers -> 3
		"",          // debounce
		"",          // heartbeat
		"",          // variables
		"y",         // confirm
	}
	a, transcript := runScript(t, lines...)

	if a.Domain.Name != "good-pack" {
		t.Errorf("name = %q after re-ask", a.Domain.Name)
	}
	if a.Domain.Language != "zh" {
		t.Errorf("language = %q after re-ask", a.Domain.Language)
	}
	if a.Goal.ProverKind != "manual" {
		t.Errorf("proverKind = %q after re-ask", a.Goal.ProverKind)
	}
	if a.Tuning.Workers != 3 {
		t.Errorf("workers = %d after re-asks", a.Tuning.Workers)
	}
	for _, want := range []string{"invalid", "help:", "want kebab-case"} {
		if !strings.Contains(transcript, want) {
			t.Errorf("transcript missing %q:\n%s", want, transcript)
		}
	}
}

func TestRunInteractiveEntityLoopAndManualProver(t *testing.T) {
	lines := append(answerBaseline(),
		"",             // language -> en
		"file",         // entity 1 name
		"Source file",  // label
		"",             // description
		"repo, path",   // dedupKey
		"",             // softIdentity -> no
		"",             // parents (none)
		"symbol",       // entity 2 name
		"",             // label
		"",             // description
		"",             // dedupKey (empty)
		"y",            // softIdentity -> yes
		"file",         // parents
		"",             // entities done
		"",             // extraFields -> none
		"manual",       // prover kind (command follow-ups skipped)
		"",             // proverName -> derived
		"",             // autoProve -> true
		"",             // tools
		`rm\s+-rf\s+/`, // deny patterns (regex with no commas)
		"",             // ask
		"",             // workers
		"",             // debounce
		"",             // heartbeat
		"GITHUB_TOKEN", // variable 1
		"",             // description
		"y",            // secret
		"",             // required -> no
		"",             // variables done
		"y",            // confirm
	)
	a, _ := runScript(t, lines...)

	if len(a.Entities) != 2 {
		t.Fatalf("entities = %+v, want 2", a.Entities)
	}
	if !reflect.DeepEqual(a.Entities[0].DedupKey, []string{"repo", "path"}) || len(a.Entities[0].Parents) != 0 {
		t.Errorf("entity[0] = %+v", a.Entities[0])
	}
	if !a.Entities[1].SoftIdentity || !reflect.DeepEqual(a.Entities[1].Parents, []string{"file"}) {
		t.Errorf("entity[1] = %+v", a.Entities[1])
	}
	if a.Goal.ProverKind != "manual" || a.Goal.ProverName != "manual" {
		t.Errorf("prover = %q/%q, want manual/manual (derived)", a.Goal.ProverKind, a.Goal.ProverName)
	}
	if len(a.Guard.DenyPatterns) != 1 {
		t.Errorf("denyPatterns = %#v", a.Guard.DenyPatterns)
	}
	if len(a.Variables) != 1 || !a.Variables[0].Secret {
		t.Errorf("variables = %+v", a.Variables)
	}
	if a.Goal.Command != nil {
		t.Errorf("manual prover collected a command: %#v", a.Goal.Command)
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("answers invalid:\n%s", strings.Join(problems, "\n"))
	}
}

func TestRunInteractiveEntityWarnOnMissingIdentity(t *testing.T) {
	lines := append(answerBaseline(),
		"",       // language
		"defect", // entity: no dedupKey, softIdentity no -> warned
		"",       // label
		"",       // description
		"",       // dedupKey
		"n",      // softIdentity
		"",       // parents
		"n",      // decline keeping -> entry re-asked
		"defect", // again
		"",       // label
		"",       // description
		"",       // dedupKey
		"y",      // softIdentity -> yes, no warning
		"",       // parents
		"",       // entities done
		"",       // extraFields
		"manual", // proverKind
		"",       // proverName
		"n",      // autoProve -> false
		"",       // tools
		"",       // deny
		"",       // ask
		"",       // workers
		"",       // debounce
		"",       // heartbeat
		"",       // variables
		"y",      // confirm
	)
	a, transcript := runScript(t, lines...)

	if len(a.Entities) != 1 || !a.Entities[0].SoftIdentity {
		t.Fatalf("entities = %+v, want one soft-identity defect", a.Entities)
	}
	if !strings.Contains(transcript, "warning:") || !strings.Contains(transcript, "no dedupKey") {
		t.Errorf("transcript does not show the identity warning:\n%s", transcript)
	}
	if a.Goal.AutoProve {
		t.Errorf("autoProve = true, want false")
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("answers invalid:\n%s", strings.Join(problems, "\n"))
	}
}

func TestRunInteractiveToolLoop(t *testing.T) {
	lines := append(answerBaseline(),
		"",                 // language
		"",                 // entities -> starter default
		"",                 // extraFields
		"command",          // proverKind
		"go, vet, ./...",   // prover command
		"",                 // passWhen
		"",                 // proverName
		"",                 // autoProve
		"run_tests",        // tool 1
		"",                 // description
		"go, test, ./...",  // command
		"worker, planner",  // roles
		"",                 // outputFormat -> text
		"600",              // timeout
		"run_build",        // tool 2
		"",                 // description
		"go, build, ./...", // command
		"worker",           // roles
		"text",             // outputFormat
		"",                 // timeout -> 0
		"",                 // tools done
		"",                 // deny
		"",                 // ask
		"",                 // workers
		"",                 // debounce
		"",                 // heartbeat
		"",                 // variables
		"y",                // confirm
	)
	a, _ := runScript(t, lines...)

	if len(a.Tools) != 2 {
		t.Fatalf("tools = %+v, want 2", a.Tools)
	}
	got := a.Tools[0]
	if got.Name != "run_tests" || !reflect.DeepEqual(got.Command, []string{"go", "test", "./..."}) ||
		!reflect.DeepEqual(got.Roles, []string{"worker", "planner"}) || got.OutputFormat != "text" || got.TimeoutSec != 600 {
		t.Errorf("tool[0] = %+v", got)
	}
	if a.Tools[1].OutputFormat != "text" || a.Tools[1].TimeoutSec != 0 {
		t.Errorf("tool[1] = %+v", a.Tools[1])
	}
	if a.Goal.Command == nil {
		t.Error("prover command missing")
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("answers invalid:\n%s", strings.Join(problems, "\n"))
	}
}

func TestRunInteractiveTestParserFollowUps(t *testing.T) {
	lines := append(answerBaseline(),
		"",                       // language
		"",                       // entities
		"severity",               // extra field 1
		"string",                 // type
		"y",                      // required
		"",                       // description
		"",                       // extraFields done
		"test-parser",            // proverKind
		"go, test, -json, ./...", // command
		"junit",                  // format (passWhen/baseline skipped for this kind)
		"y",                      // baseline -> yes
		"",                       // proverName
		"",                       // autoProve -> true
		"",                       // tools
		"",                       // deny
		"",                       // ask
		"",                       // workers
		"",                       // debounce
		"",                       // heartbeat
		"",                       // variables
		"y",                      // confirm
	)
	a, _ := runScript(t, lines...)

	if a.Goal.ProverKind != "test-parser" || a.Goal.Format != "junit" || !a.Goal.Baseline {
		t.Errorf("goal = %+v", a.Goal)
	}
	if len(a.Finding.ExtraFields) != 1 || a.Finding.ExtraFields[0].Name != "severity" ||
		a.Finding.ExtraFields[0].Type != "string" || !a.Finding.ExtraFields[0].Required {
		t.Errorf("extraFields = %+v", a.Finding.ExtraFields)
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("answers invalid:\n%s", strings.Join(problems, "\n"))
	}
}

// manualSessionScript answers everything up to (but not including) the
// final confirm prompt with defaults, choosing the manual prover so no
// command follow-ups appear.
func manualSessionScript(tail ...string) []string {
	lines := append(answerBaseline(),
		"",       // language -> en
		"",       // entities -> starter default
		"",       // extraFields -> none
		"manual", // proverKind
		"",       // proverName
		"",       // autoProve -> true
		"",       // tools
		"",       // deny
		"",       // ask
		"",       // workers
		"",       // debounce
		"",       // heartbeat
		"",       // variables
	)
	return append(lines, tail...)
}

func TestRunInteractiveConfirmGate(t *testing.T) {
	// Declining at the confirm prompt aborts with ErrAborted.
	lines := manualSessionScript("n")
	var out bytes.Buffer
	_, err := RunInteractive(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted\ntranscript:\n%s", err, out.String())
	}

	// Garbage at the confirm prompt re-asks; then accept.
	lines = manualSessionScript("banana", "y")
	a, transcript := runScript(t, lines...)
	if a == nil || a.Domain.Name != "demo-pack" {
		t.Fatalf("answers after confirm re-ask wrong: %+v", a)
	}
	if !strings.Contains(transcript, "answer y, n, or edit") {
		t.Errorf("garbage confirm answer was not reported:\n%s", transcript)
	}
}

func TestRunInteractiveConfirmRejectsInvalidAnswers(t *testing.T) {
	// A variable that can never resolve fails the confirm-time validation;
	// the user declines to fix it and aborts.
	lines := append(answerBaseline(),
		"",       // language
		"",       // entities -> default
		"",       // extraFields
		"manual", // proverKind
		"",       // proverName
		"",       // autoProve
		"",       // tools
		"",       // deny
		"",       // ask
		"",       // workers
		"",       // debounce
		"",       // heartbeat
		"MY_VAR", // variable
		"",       // description
		"n",      // secret
		"n",      // required -> warned
		"y",      // keep anyway
		"",       // variables done
		"y",      // confirm -> problems printed, re-asks
		"n",      // give up
	)
	var out bytes.Buffer
	_, err := RunInteractive(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted\ntranscript:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "never resolve") {
		t.Errorf("transcript does not show the validation problem:\n%s", out.String())
	}
}

func TestRunInteractiveEditReloadsAnswers(t *testing.T) {
	t.Setenv("EDITOR", "") // no editor spawn in tests: hand-edit path
	lines := append(answerBaseline(),
		"",       // language
		"",       // entities -> default
		"",       // extraFields
		"manual", // proverKind
		"",       // proverName
		"",       // autoProve
		"",       // tools
		"",       // deny
		"",       // ask
		"",       // workers
		"",       // debounce
		"",       // heartbeat
		"",       // variables
		"edit",   // confirm -> temp YAML path printed, wait for Enter
		"",       // press Enter (reload, unchanged)
		"y",      // confirm
	)
	var out bytes.Buffer
	a, err := RunInteractive(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if err != nil {
		t.Fatalf("RunInteractive failed: %v\ntranscript:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), ".yaml") {
		t.Errorf("transcript does not name the temp answers path:\n%s", out.String())
	}
	if a.Domain.Name != "demo-pack" || len(a.Entities) != 1 {
		t.Errorf("reloaded answers wrong: %+v", a.Domain)
	}
	if problems := ValidateAnswers(a); len(problems) > 0 {
		t.Errorf("reloaded answers invalid:\n%s", strings.Join(problems, "\n"))
	}
}

func TestRunInteractiveTruncatedInputErrors(t *testing.T) {
	var out bytes.Buffer
	_, err := RunInteractive(strings.NewReader("demo-pack\n"), &out)
	if err == nil || !strings.Contains(err.Error(), "reading input") {
		t.Fatalf("err = %v, want a reading-input error", err)
	}
}

func TestRunInteractiveNoConfirmSkipsFinalPrompt(t *testing.T) {
	lines := append(answerBaseline(),
		"", // language
		"", // entities
		"", // extraFields
		"manual",
		"", // proverName
		"", // autoProve
		"", // tools
		"", // deny
		"", // ask
		"", // workers
		"", // debounce
		"", // heartbeat
		"", // variables
	) // no confirm line
	var out bytes.Buffer
	a, err := RunInteractiveNoConfirm(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if err != nil {
		t.Fatalf("RunInteractiveNoConfirm failed: %v\ntranscript:\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "Generate pack from these answers?") {
		t.Error("confirmation prompt was printed despite NoConfirm")
	}
	if a.Domain.Name != "demo-pack" {
		t.Errorf("answers = %+v", a.Domain)
	}
}
