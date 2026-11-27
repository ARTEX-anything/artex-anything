package wizard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/artex-anything/artex-anything/pack"
)

// ---------------------------------------------------------------------------
// Answers fixtures
// ---------------------------------------------------------------------------

// baseAnswers builds a dev-like, fully populated Answers: a support/ops
// domain with an entity hierarchy, finding extras, a guard set, pack tools,
// tuning and variables — parameterized by prover kind and language for the
// matrix.
type answersOpts struct {
	kind      string
	lang      string
	withTools bool
	withGuard bool
	withTune  bool
}

func baseAnswers(o answersOpts) *Answers {
	a := &Answers{
		APIVersion: SurveyAPIVersion,
		Domain: DomainAnswers{
			Name:        "ticket-ops",
			Description: "Triage, reproduce, and resolve customer tickets against a live service.",
			Keywords:    []string{"support", "triage", "ops"},
			Language:    o.lang,
		},
		Entities: []EntityAnswers{
			{Name: "service", Label: "Service", DedupKey: []string{"name"},
				Description: "A deployed service instance"},
			{Name: "ticket", Label: "Ticket", DedupKey: []string{"service", "external_id"},
				Parents: []string{"service"}},
			{Name: "defect", Label: "Defect", SoftIdentity: true,
				Parents:     []string{"ticket"},
				Description: "A defect instance; identity by repro signature"},
		},
		Finding: FindingAnswers{ExtraFields: []FieldAnswer{
			{Name: "severity", Type: "string", Required: true, Description: "sev1..sev4"},
			{Name: "component", Type: "string"},
			{Name: "reproducible", Type: "boolean"},
		}},
		Goal: GoalAnswers{
			AutoProve:  o.kind == "command" || o.kind == "test-parser",
			ProverKind: o.kind,
			Command:    []string{"pytest", "-q", "tests/"},
			Format:     "junit",
			PassWhen:   "exitZero",
			Baseline:   o.kind == "test-parser",
		},
	}
	if o.withTools {
		a.Tools = []ToolAnswers{
			{Name: "run_suite", Description: "Run the service test suite",
				Command: []string{"pytest", "-q", "tests/"}, Roles: []string{"worker", "planner"},
				OutputFormat: "junit", TimeoutSec: 300},
			{Name: "fetch_logs", Description: "Fetch recent service logs",
				Command: []string{"scripts/logs.sh", "--tail", "200"}, Roles: []string{"worker"},
				TimeoutSec: 30},
			{Name: "inspect_dashboard", Description: "Dump dashboard snapshot",
				Command: []string{"scripts/dash.sh"}, Roles: []string{"main"},
				OutputFormat: "json", TimeoutSec: 60},
		}
	}
	if o.withGuard {
		a.Guard = GuardAnswers{
			DenyPatterns: []string{`rm\s+-rf\s+/`, "git push --force"},
			AskPatterns:  []string{"git commit", "curl|wget"},
		}
	}
	if o.withTune {
		a.Tuning = TuningAnswers{Workers: 2, DebounceMs: 400, HeartbeatSeconds: 600}
	}
	a.Variables = []VariableAnswer{
		{Name: "DEPLOY_TOKEN", Secret: true, Required: true, Description: "deploy API token"},
		{Name: "STATUS_URL", Required: true, Description: "status page base URL"},
	}
	if o.lang == "zh" {
		a.Domain.Description = "针对在线服务的工单分派、复现与解决。"
	}
	return a
}

// ---------------------------------------------------------------------------
// GOLDEN + MATRIX: every generated pack must pass pack.ValidatePack.
// ---------------------------------------------------------------------------

func TestGeneratedPackPassesValidatePack_Matrix(t *testing.T) {
	kinds := []string{"command", "test-parser", "judge", "manual"}
	langs := []string{"en", "zh"}
	bools := []bool{false, true}

	var rows int
	for _, kind := range kinds {
		for _, lang := range langs {
			for _, tools := range bools {
				for _, guard := range bools {
					for _, tune := range bools {
						rows++
						name := kind + "/" + lang +
							"/tools=" + b2s(tools) + "/guard=" + b2s(guard) + "/tuning=" + b2s(tune)
						t.Run(name, func(t *testing.T) {
							a := baseAnswers(answersOpts{
								kind: kind, lang: lang,
								withTools: tools, withGuard: guard, withTune: tune,
							})
							dir := filepath.Join(t.TempDir(), "pack")
							if err := Generate(a, dir); err != nil {
								t.Fatalf("Generate(%s): %v", name, err)
							}
							if err := pack.ValidatePack(dir); err != nil {
								t.Fatalf("ValidatePack(%s) failed:\n%v", name, err)
							}
							assertInventory(t, dir, kind)
							assertMarker(t, dir)
						})
					}
				}
			}
		}
	}
	if rows != 64 {
		t.Fatalf("matrix ran %d rows, want 64", rows)
	}
}

func b2s(b bool) string {
	if b {
		return "y"
	}
	return "n"
}

// assertInventory checks the generated file set matches the pack spec layout.
func assertInventory(t *testing.T, dir, proverKind string) {
	t.Helper()
	want := []string{
		"pack.yaml",
		"prompts/planner.md",
		"prompts/worker.md",
		"prompts/main.md",
		"policies/tool-judge.md",
		"REVIEW.md",
		markerFileName,
	}
	if proverKind == "judge" {
		want = append(want, "policies/prover-rubric.md")
	}
	for _, rel := range want {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("missing generated file %s: %v", rel, err)
		}
	}
	if proverKind != "judge" {
		if _, err := os.Stat(filepath.Join(dir, "policies", "prover-rubric.md")); err == nil {
			t.Errorf("policies/prover-rubric.md written for non-judge prover %q", proverKind)
		}
	}
}

func assertMarker(t *testing.T, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, markerFileName))
	if err != nil {
		t.Fatalf("marker file: %v", err)
	}
	if !strings.Contains(string(raw), "wizard-version: "+wizardVersion) {
		t.Errorf("marker missing wizard version; got:\n%s", raw)
	}
}

// ---------------------------------------------------------------------------
// pack.yaml shape: built through the pack.Pack types, so a structural spot
// check per prover kind guards the answers→manifest mapping.
// ---------------------------------------------------------------------------

func TestGeneratedPackYAMLShape(t *testing.T) {
	t.Run("command prover wires run_prover and goalTemplate", func(t *testing.T) {
		dir := gen(t, baseAnswers(answersOpts{kind: "command", withTools: true, withGuard: true, withTune: true}))
		p, err := pack.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if p.APIVersion != pack.APIVersion || p.Name != "ticket-ops" || p.Version != "0.1.0" {
			t.Errorf("identity: %+v", p)
		}
		if p.Requires.Engine != ">=0.1 <1.0" {
			t.Errorf("requires.engine = %q", p.Requires.Engine)
		}
		pr, ok := p.ProverByName("command")
		if !ok {
			t.Fatalf("prover %q missing", "command")
		}
		if pr.Kind != "command" || pr.PassWhen != "exitZero" ||
			strings.Join(pr.Command, " ") != "pytest -q tests/" {
			t.Errorf("command prover spec: %+v", pr)
		}
		if gt := p.Domain.Nodes.GoalTemplate; gt.Prover != "command" || !gt.AutoProve ||
			len(gt.Fields) != 1 || gt.Fields[0].Name != "criteria" ||
			gt.Fields[0].Type != "string" || !gt.Fields[0].Required {
			t.Errorf("goalTemplate: %+v", gt)
		}
		fs := p.Domain.Nodes.PayloadSchemas["finding"]
		if fs == nil || fs["type"] != "object" {
			t.Fatalf("finding schema: %+v", fs)
		}
		req := fs["required"].([]any)
		if len(req) != 2 || req[0] != "title" || req[1] != "severity" {
			t.Errorf("finding required: %v", req)
		}
		var runProver, runSuite *pack.ToolSpec
		for i := range p.Tools {
			switch p.Tools[i].Name {
			case "run_prover":
				runProver = &p.Tools[i]
			case "run_suite":
				runSuite = &p.Tools[i]
			}
		}
		if runProver == nil {
			t.Fatal("run_prover tool missing for command prover")
		}
		if runProver.Kind != "cli" || !eqStr(runProver.Roles, []string{"planner", "worker"}) {
			t.Errorf("run_prover: %+v", runProver)
		}
		// Role tool lists bind GRAPH tools only; cli tools (run_prover,
		// run_suite) attach through their tools[].roles scoping — a cli name
		// in a role list is rejected by Validate and a runtime no-op.
		planner, _ := p.RoleByKey("planner")
		if !containsStr(planner.Tools, "list_facts") || !containsStr(planner.Tools, "prove_goal") {
			t.Errorf("planner tools: %v", planner.Tools)
		}
		worker, _ := p.RoleByKey("worker")
		for _, want := range []string{"insert_entities", "record_fact", "report_finding", "node_detail"} {
			if !containsStr(worker.Tools, want) {
				t.Errorf("worker tools missing %q: %v", want, worker.Tools)
			}
		}
		main, _ := p.RoleByKey("main")
		if !eqStr(main.Tools, []string{"graph_overview", "list_facts", "node_detail"}) {
			t.Errorf("main tools: %v", main.Tools)
		}
		if runSuite == nil || runSuite.Kind != "cli" || !containsStr(runSuite.Roles, "worker") {
			t.Errorf("run_suite tool (roles-scoped): %+v", runSuite)
		}
		if len(p.Guard.Rules) != 4 || p.Guard.Rules[0].Action != "deny" || p.Guard.Rules[3].Action != "ask" {
			t.Errorf("guard rules: %+v", p.Guard.Rules)
		}
		for _, r := range p.Guard.Rules {
			if r.Match.Tool != "Bash" || r.Match.Input == "" {
				t.Errorf("guard rule match: %+v", r.Match)
			}
		}
		if p.Guard.JudgePolicy != "policies/tool-judge.md" {
			t.Errorf("judgePolicy: %q", p.Guard.JudgePolicy)
		}
		if p.Tuning.Workers != 2 || p.Tuning.DebounceMs != 400 || p.Tuning.HeartbeatSeconds != 600 {
			t.Errorf("tuning: %+v", p.Tuning)
		}
		if len(p.Variables) != 2 || !p.Variables[0].Secret || p.Variables[0].Default != "" {
			t.Errorf("variables: %+v", p.Variables)
		}
	})

	t.Run("test-parser prover carries format and baseline", func(t *testing.T) {
		dir := gen(t, baseAnswers(answersOpts{kind: "test-parser"}))
		p, err := pack.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		pr, _ := p.ProverByName("test-parser")
		if pr.Format != "junit" || !pr.Baseline {
			t.Errorf("test-parser spec: %+v", pr)
		}
	})

	t.Run("judge prover binds rubric and no run_prover", func(t *testing.T) {
		dir := gen(t, baseAnswers(answersOpts{kind: "judge", withTools: true}))
		p, err := pack.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		pr, _ := p.ProverByName("judge")
		if pr.Rubric != "policies/prover-rubric.md" {
			t.Errorf("judge rubric: %q", pr.Rubric)
		}
		if toolNamed(p, "run_prover") {
			t.Error("run_prover present for judge prover")
		}
		// judge forces autoProve off: nothing machine-checkable to auto-run.
		if p.Domain.Nodes.GoalTemplate.AutoProve {
			t.Error("autoProve set for judge prover")
		}
	})

	t.Run("manual prover approves by main", func(t *testing.T) {
		dir := gen(t, baseAnswers(answersOpts{kind: "manual"}))
		p, err := pack.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		pr, _ := p.ProverByName("manual")
		if !eqStr(pr.Approvers, []string{"main"}) {
			t.Errorf("manual approvers: %v", pr.Approvers)
		}
		if toolNamed(p, "run_prover") {
			t.Error("run_prover present for manual prover")
		}
	})

	t.Run("default prover name is the kind name; explicit name wins", func(t *testing.T) {
		a := baseAnswers(answersOpts{kind: "command"})
		dir := gen(t, a)
		p, _ := pack.Load(dir)
		if _, ok := p.ProverByName("command"); !ok {
			t.Error("default prover name should be the kind name")
		}
		a.Goal.ProverName = "suite-green"
		dir2 := gen(t, a)
		p2, err := pack.Load(dir2)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p2.ProverByName("suite-green"); !ok {
			t.Error("explicit proverName not used")
		}
		if p2.Domain.Nodes.GoalTemplate.Prover != "suite-green" {
			t.Errorf("goalTemplate.prover = %q", p2.Domain.Nodes.GoalTemplate.Prover)
		}
	})
}

func toolNamed(p *pack.Pack, name string) bool {
	for i := range p.Tools {
		if p.Tools[i].Name == name {
			return true
		}
	}
	return false
}

func eqStr(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Determinism: identical Answers ⇒ byte-identical output.
// ---------------------------------------------------------------------------

func TestDeterminism(t *testing.T) {
	a := baseAnswers(answersOpts{kind: "test-parser", lang: "zh", withTools: true, withGuard: true, withTune: true})
	dir1 := filepath.Join(t.TempDir(), "one")
	dir2 := filepath.Join(t.TempDir(), "two")
	if err := Generate(a, dir1); err != nil {
		t.Fatal(err)
	}
	if err := Generate(a, dir2); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, dir := range []string{dir1, dir2} {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, rerr := filepath.Rel(dir, path)
			if rerr != nil {
				return rerr
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			if prev, seen := files[rel]; seen {
				if !bytes.Equal(prev, raw) {
					t.Errorf("non-deterministic output: %s differs between runs", rel)
				}
			} else {
				files[rel] = raw
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no files generated")
	}
	// WithTimestamp is the only sanctioned source of difference.
	dir3 := filepath.Join(t.TempDir(), "three")
	if err := GenerateWith(a, dir3, WithTimestamp(testTime)); err != nil {
		t.Fatal(err)
	}
	m1, _ := os.ReadFile(filepath.Join(dir1, markerFileName))
	m3, _ := os.ReadFile(filepath.Join(dir3, markerFileName))
	if bytes.Equal(m1, m3) {
		t.Error("WithTimestamp should change the marker (provenance), got identical markers")
	}
	if string(m3) != string(testMarkerBytes()) {
		t.Errorf("marker with timestamp unexpected:\n%s", m3)
	}
}

var testTime = mustTime("2026-03-04T05:06:07Z")

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func testMarkerBytes() []byte {
	return []byte(strings.Join([]string{
		"generated-by: ARTEX-anything setup wizard",
		"wizard-version: " + wizardVersion,
		"survey-api-version: " + SurveyAPIVersion,
		"generated-at: 2026-03-04T05:06:07Z",
		"",
		"This directory was machine-generated and is regenerable: rerunning the",
		"wizard with AllowRegenerate replaces the files it owns. Anything you add",
		"yourself is preserved; edits you make to generated files are overwritten.",
		"",
	}, "\n"))
}

// ---------------------------------------------------------------------------
// Overwrite safety: human work is never overwritten; only marker-bearing
// directories regenerate, and regeneration preserves human-added files.
// ---------------------------------------------------------------------------

func TestOverwriteSafety(t *testing.T) {
	a := baseAnswers(answersOpts{kind: "command", withTools: true})
	dir := filepath.Join(t.TempDir(), "pack")

	if err := Generate(a, dir); err != nil {
		t.Fatal(err)
	}
	err := Generate(a, dir)
	if !errors.Is(err, ErrDirNotEmpty) {
		t.Fatalf("second Generate: want ErrDirNotEmpty, got %v", err)
	}

	// Regeneration works only on the marker-bearing dir.
	if err := GenerateWith(a, dir, AllowRegenerate()); err != nil {
		t.Fatalf("AllowRegenerate on generated dir: %v", err)
	}

	// A human-owned dir (no marker) is never touched, even with the option.
	human := filepath.Join(t.TempDir(), "human")
	if err := os.MkdirAll(human, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(human, "notes.txt"), []byte("human work"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = GenerateWith(a, human, AllowRegenerate())
	if !errors.Is(err, ErrNotRegenerable) {
		t.Fatalf("regenerate human dir: want ErrNotRegenerable, got %v", err)
	}
	raw, rerr := os.ReadFile(filepath.Join(human, "notes.txt"))
	if rerr != nil || string(raw) != "human work" {
		t.Fatalf("human file damaged: %v %q", rerr, raw)
	}

	// Regeneration preserves human-added files inside a generated dir.
	extra := filepath.Join(dir, "prompts", "extra-note.md")
	if err := os.WriteFile(extra, []byte("human note"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateWith(a, dir, AllowRegenerate()); err != nil {
		t.Fatal(err)
	}
	raw, rerr = os.ReadFile(extra)
	if rerr != nil || string(raw) != "human note" {
		t.Fatalf("human-added file lost on regenerate: %v", rerr)
	}

	// And the wizard's own files are intact post-regeneration.
	if err := pack.ValidatePack(dir); err != nil {
		t.Fatalf("ValidatePack after regenerate: %v", err)
	}

	// A regular file at the target path is refused.
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(a, file); err == nil {
		t.Fatal("Generate onto a file path should fail")
	}
}

// ---------------------------------------------------------------------------
// Template var audit: generated prompts reference ONLY the engine's
// promptData variables — this is what makes missingkey=error safe at runtime.
// ---------------------------------------------------------------------------

var engineVarAllowlist = map[string]bool{
	"Now": true, "Task.Goal": true, "Task.ID": true,
	"Pack.Name": true, "Pack.Version": true,
	"ArtifactsDir": true, "Role": true,
}

var engineVarRE = regexp.MustCompile(`\{\{\s*\.([A-Za-z0-9_.]+)\s*\}\}`)

func TestGeneratedPromptsOnlyUseEngineVars(t *testing.T) {
	// Render a judge pack: judge rows skip no template branch material.
	a := baseAnswers(answersOpts{kind: "command", lang: "en"})
	dir := gen(t, a)
	audit := func(t *testing.T, dir, lang string) {
		t.Helper()
		for _, role := range []string{"planner", "worker", "main"} {
			raw, err := os.ReadFile(filepath.Join(dir, "prompts", role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range engineVarRE.FindAllStringSubmatch(string(raw), -1) {
				if !engineVarAllowlist[m[1]] {
					t.Errorf("%s.%s prompt uses non-engine var {{.%s}}", lang, role, m[1])
				}
			}
		}
	}
	audit(t, dir, "en")

	zh := gen(t, baseAnswers(answersOpts{kind: "judge", lang: "zh", withGuard: true}))
	audit(t, zh, "zh")
}

// enginePromptData mirrors engine/loop's promptData (missingkey=error): the
// generated prompts must render cleanly against exactly this shape.
type engineTaskView struct {
	ID          int64
	Goal        string
	Description string
}

type enginePackView struct {
	Name    string
	Version string
}

type enginePromptData struct {
	Now          string
	Task         engineTaskView
	Pack         enginePackView
	ArtifactsDir string
	Role         string
}

func TestGeneratedPromptsRenderUnderEnginePromptData(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		for _, kind := range []string{"command", "test-parser", "judge", "manual"} {
			a := baseAnswers(answersOpts{kind: kind, lang: lang, withTools: true})
			dir := gen(t, a)
			for _, role := range []string{"planner", "worker", "main"} {
				raw, err := os.ReadFile(filepath.Join(dir, "prompts", role+".md"))
				if err != nil {
					t.Fatal(err)
				}
				tpl, err := template.New(role).Option("missingkey=error").Parse(string(raw))
				if err != nil {
					t.Fatalf("%s/%s/%s: parse: %v", lang, kind, role, err)
				}
				var out strings.Builder
				data := enginePromptData{
					Now:          "2026-11-26T00:00:00Z",
					Task:         engineTaskView{ID: 7, Goal: "fix the flaky checkout test", Description: ""},
					Pack:         enginePackView{Name: "ticket-ops", Version: "0.1.0"},
					ArtifactsDir: "/tmp/artifacts",
					Role:         role,
				}
				if err := tpl.Execute(&out, data); err != nil {
					t.Fatalf("%s/%s/%s: engine-shape render: %v", lang, kind, role, err)
				}
				rendered := out.String()
				if !strings.Contains(rendered, "fix the flaky checkout test") {
					t.Errorf("%s/%s/%s: rendered prompt lost the task goal", lang, kind, role)
				}
				if strings.Contains(rendered, "{{") {
					t.Errorf("%s/%s/%s: unrendered template actions remain", lang, kind, role)
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Language variants: zh renders fully and carries no leftover en doctrine.
// ---------------------------------------------------------------------------

var zhForbiddenMarkers = []string{
	"hard floor", "single mandate", "acceptance criteria", "Planner doctrine",
	"reproduction", "Decompose into",
}

func TestZhVariantIsFullyLocalized(t *testing.T) {
	a := baseAnswers(answersOpts{kind: "judge", lang: "zh", withTools: true, withGuard: true})
	dir := gen(t, a)
	en := gen(t, baseAnswers(answersOpts{kind: "judge", lang: "en", withTools: true, withGuard: true}))
	for _, role := range []string{"planner", "worker", "main"} {
		zraw, err := os.ReadFile(filepath.Join(dir, "prompts", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		zs := string(zraw)
		if !strings.Contains(zs, "{{.Task.Goal}}") {
			t.Errorf("zh %s prompt lost the task-goal placeholder", role)
		}
		for _, marker := range zhForbiddenMarkers {
			if strings.Contains(zs, marker) {
				t.Errorf("zh %s prompt contains en doctrine marker %q", role, marker)
			}
		}
	}

	// Positive control: the markers we forbid in zh actually exist in the
	// en doctrine (so the absence test above means something).
	eplanner, err := os.ReadFile(filepath.Join(en, "prompts", "planner.md"))
	if err != nil {
		t.Fatal(err)
	}
	eworker, err := os.ReadFile(filepath.Join(en, "prompts", "worker.md"))
	if err != nil {
		t.Fatal(err)
	}
	for marker, raw := range map[string][]byte{
		"hard floor": eplanner, "Decompose the task goal into": eplanner,
		"single mandate": eworker, "acceptance criteria": eworker,
	} {
		if !strings.Contains(string(raw), marker) {
			t.Errorf("en positive control failed: marker %q not found", marker)
		}
	}
	// REVIEW.md also localizes.
	zraw, err := os.ReadFile(filepath.Join(dir, "REVIEW.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(zraw), SurveyAPIVersion) {
		t.Error("zh REVIEW.md lost the answers snapshot")
	}
}

// ---------------------------------------------------------------------------
// Doctrine: outcome goals only. The planner prompts pin the anti-process-goal
// rules (task-2 run analysis: planners invented fact-count quotas, "a
// validation script exists" goals, and duplicate intents); the worker prompt
// pins the no-engine-DB rule. The same markers must appear in the shipped
// dev-pack prompts so the exemplar and the templates stay in lockstep.
// ---------------------------------------------------------------------------

var outcomeGoalMarkers = []string{
	// 1. goals are user-visible outcomes, never process metrics.
	"measure the PROCESS instead of the DELIVERABLE",
	"fact-count quotas",
	// 2. goal cap.
	"at most 2 additional goals",
	// 3. means are intents, not goals.
	"are INTENTS (worker work), never goals",
	// 4. write-first-verify-once.
	"verify ONCE with the cheapest sufficient check",
	// 5. duplicate-intent guard.
	"never dispatch two intents whose deliverable is the same file or artifact",
	// fact discipline scoped to decision-changing facts.
	"Facts serve decisions, not volume",
}

var outcomeGoalMarkersZh = []string{
	"度量**过程**而非**交付物**的目标",
	"事实数量配额",
	"最多 2 个额外目标",
	"都是**意图**（worker 的工作），绝不是目标",
	"然后用最省的足够检查只验证一次",
	"绝不要派发两个交付物指向同一文件或产物的意图",
	"事实为决策服务，而不是数量",
}

var noEngineDBMarker = "do NOT attempt to inspect the engine database"
var noEngineDBMarkerZh = "绝不要去查看引擎数据库"

// doctrineContains matches a doctrine marker modulo line wrapping: prompts
// are hand-wrapped prose, so markers are pinned as phrases, not lines.
func doctrineContains(haystack, marker string) bool {
	norm := func(s string) string {
		return strings.Join(strings.Fields(s), " ")
	}
	return strings.Contains(norm(haystack), norm(marker))
}

func TestPlannerDoctrineOutcomeGoalsOnly(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		t.Run(lang, func(t *testing.T) {
			dir := gen(t, baseAnswers(answersOpts{kind: "command", lang: lang, withTools: true}))
			planner, err := os.ReadFile(filepath.Join(dir, "prompts", "planner.md"))
			if err != nil {
				t.Fatal(err)
			}
			worker, err := os.ReadFile(filepath.Join(dir, "prompts", "worker.md"))
			if err != nil {
				t.Fatal(err)
			}
			markers := outcomeGoalMarkers
			dbMarker := noEngineDBMarker
			if lang == "zh" {
				markers, dbMarker = outcomeGoalMarkersZh, noEngineDBMarkerZh
			}
			for _, marker := range markers {
				if !doctrineContains(string(planner), marker) {
					t.Errorf("planner prompt (%s) lost doctrine marker %q", lang, marker)
				}
			}
			if !doctrineContains(string(worker), dbMarker) {
				t.Errorf("worker prompt (%s) lost doctrine marker %q", lang, dbMarker)
			}
		})
	}
}

// TestDevPackPromptsCarryDoctrineMarkers keeps examples/dev (the exemplar the
// templates were adapted from) in lockstep with the wizard templates: both
// must teach outcome-goals-only planning and the no-engine-DB worker rule.
func TestDevPackPromptsCarryDoctrineMarkers(t *testing.T) {
	planner, err := os.ReadFile(filepath.Join("..", "examples", "dev", "prompts", "planner.md"))
	if err != nil {
		t.Fatalf("read dev planner prompt: %v", err)
	}
	worker, err := os.ReadFile(filepath.Join("..", "examples", "dev", "prompts", "worker.md"))
	if err != nil {
		t.Fatalf("read dev worker prompt: %v", err)
	}
	for _, marker := range outcomeGoalMarkers {
		if !doctrineContains(string(planner), marker) {
			t.Errorf("dev planner prompt lost doctrine marker %q", marker)
		}
	}
	if !doctrineContains(string(worker), noEngineDBMarker) {
		t.Errorf("dev worker prompt lost doctrine marker %q", noEngineDBMarker)
	}
	// Positive control: zh markers must be absent from the en doctrine (they
	// are distinct strings, so a lockstep regression cannot hide).
	enPlanner := gen(t, baseAnswers(answersOpts{kind: "command", lang: "en"}))
	raw, err := os.ReadFile(filepath.Join(enPlanner, "prompts", "planner.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range outcomeGoalMarkersZh {
		if strings.Contains(string(raw), marker) {
			t.Errorf("en planner prompt contains zh marker %q", marker)
		}
	}
}

func TestReviewContainsAnswersSnapshot(t *testing.T) {
	a := baseAnswers(answersOpts{kind: "manual", lang: "en"})
	dir := gen(t, a)
	raw, err := os.ReadFile(filepath.Join(dir, "REVIEW.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{SurveyAPIVersion, "ticket-ops", "DEPLOY_TOKEN", wizardVersion} {
		if !strings.Contains(s, want) {
			t.Errorf("REVIEW.md missing %q", want)
		}
	}
}

// ---------------------------------------------------------------------------
// Rubric: judge packs embed the EDIT-ME stub with the domain injected.
// ---------------------------------------------------------------------------

func TestJudgeRubricStubIsMarkedAndDomainInjected(t *testing.T) {
	dir := gen(t, baseAnswers(answersOpts{kind: "judge"}))
	raw, err := os.ReadFile(filepath.Join(dir, "policies", "prover-rubric.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "EDIT-ME") {
		t.Error("rubric missing EDIT-ME marker")
	}
	if !strings.Contains(s, "ticket-ops") {
		t.Error("rubric missing injected domain name")
	}
}

// ---------------------------------------------------------------------------
// generatePrecheck: bad answers are rejected before any file is written.
// ---------------------------------------------------------------------------

func TestGeneratePrecheckRejectsBadAnswers(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Answers)
	}{
		{"empty pack name", func(a *Answers) { a.Domain.Name = "" }},
		{"bad pack name", func(a *Answers) { a.Domain.Name = "Not Kebab!" }},
		{"bad language", func(a *Answers) { a.Domain.Language = "de" }},
		{"no entities", func(a *Answers) { a.Entities = nil }},
		{"entity without identity", func(a *Answers) {
			a.Entities[1].DedupKey = nil
		}},
		{"entity parent not declared", func(a *Answers) {
			a.Entities[1].Parents = []string{"ghost"}
		}},
		{"finding field bad type", func(a *Answers) {
			a.Finding.ExtraFields[0].Type = "array"
		}},
		{"finding field duplicate", func(a *Answers) {
			a.Finding.ExtraFields = append(a.Finding.ExtraFields, a.Finding.ExtraFields[0])
		}},
		{"unknown prover kind", func(a *Answers) { a.Goal.ProverKind = "vibes" }},
		{"command prover without command", func(a *Answers) {
			a.Goal.Command = nil
		}},
		{"test-parser bad format", func(a *Answers) {
			a.Goal.ProverKind = "test-parser"
			a.Goal.Format = "csv"
		}},
		{"bad passWhen", func(a *Answers) {
			a.Goal.ProverKind = "command"
			a.Goal.PassWhen = "exitNonzero"
		}},
		{"baseline on wrong kind", func(a *Answers) {
			a.Goal.ProverKind = "command"
			a.Goal.Baseline = true
		}},
		{"tool shadowing engine tool", func(a *Answers) {
			a.Tools = []ToolAnswers{{Name: "list_facts", Command: []string{"x"}, Roles: []string{"worker"}}}
		}},
		{"tool named run_prover", func(a *Answers) {
			a.Tools = []ToolAnswers{{Name: "run_prover", Command: []string{"x"}, Roles: []string{"worker"}}}
		}},
		{"tool without roles", func(a *Answers) {
			a.Tools = []ToolAnswers{{Name: "t1", Command: []string{"x"}}}
		}},
		{"tool bad outputFormat", func(a *Answers) {
			a.Tools = []ToolAnswers{{Name: "t1", Command: []string{"x"}, Roles: []string{"worker"}, OutputFormat: "xml"}}
		}},
		{"empty deny pattern", func(a *Answers) {
			a.Guard.DenyPatterns = []string{"  "}
		}},
		{"negative tuning", func(a *Answers) {
			a.Tuning.Workers = -1
		}},
		{"unresolvable variable", func(a *Answers) {
			a.Variables = []VariableAnswer{{Name: "V1"}}
		}},
		{"duplicate variable", func(a *Answers) {
			a.Variables = append(a.Variables, a.Variables[0])
		}},
		{"bad apiVersion", func(a *Answers) { a.APIVersion = "artex-anything.dev/survey/v2" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := baseAnswers(answersOpts{kind: "command", withTools: true, withGuard: true})
			tc.mutate(a)
			if probs := generatePrecheck(a); len(probs) == 0 {
				t.Fatal("precheck accepted bad answers")
			}
			// And Generate refuses to write anything.
			dir := filepath.Join(t.TempDir(), "pack")
			if err := Generate(a, dir); err == nil {
				t.Fatal("Generate accepted bad answers")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("Generate wrote output despite pre-check failure (dir exists): %v", err)
			}
		})
	}
}

func TestGenerateRejectsNilAnswersAndEmptyDir(t *testing.T) {
	if err := Generate(nil, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("nil answers accepted")
	}
	if err := Generate(baseAnswers(answersOpts{kind: "manual"}), ""); err == nil {
		t.Error("empty outDir accepted")
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func gen(t *testing.T, a *Answers) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack")
	if err := Generate(a, dir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return dir
}
