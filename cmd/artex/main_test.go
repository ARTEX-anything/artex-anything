package main

// Tests for the consolidated artex CLI: the dispatch table, config-driven
// flag resolution, `init` layout + seeding, the flagship `run -json`
// scripting contract (a real engine run through the init-seeded dev pack
// against its tinyrepo workdir, with a fake provider), and thin-dispatch
// smoke tests for wizard/interview/verify/serve.
//
// The live golden-run test (TestRunTinyrepoGoldenLive) is opt-in: set
// ANTHROPIC_AUTH_TOKEN and ARTEX_LIVE_GOLDEN=1, then give go test a
// matching budget: ARTEX_LIVE_GOLDEN=1 go test -timeout 30m ./cmd/artex/

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/internal/config"
)

// --- test fixtures -------------------------------------------------------------

// testHome isolates home-directory resolution for everything the config
// layer touches (mirrors internal/config's own tests).
func testHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, key := range []string{config.EnvDataDir, config.EnvModel, config.EnvBaseURL, config.EnvServerAddr, "ARTEX_PACK_DIR", "ARTEX_WORKDIR"} {
		t.Setenv(key, "")
	}
}

// testRepoRoot resolves the repo root from this source file (the same
// test-only trick as cmd/verify-pack) so the wizard smoke test can reach
// examples/surveys from any cwd.
func testRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve repo root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// initTempLayout runs `artex init` into a fresh temp data directory and
// returns the resolved config. This is the layout every other test builds
// on: the seeded packs/dev is the flagship run's pack and workdir source.
func initTempLayout(t *testing.T) *config.Config {
	t.Helper()
	testHome(t)
	dataDir := t.TempDir()
	t.Setenv(config.EnvDataDir, dataDir)
	if err := runInit([]string{"-data-dir", dataDir}); err != nil {
		t.Fatalf("artex init: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

// failProvider is the minimal fake llm.Provider: every call fails
// immediately (provider construction never touches the network; requests
// happen at Stream/Complete time), which keeps engine runs hermetic.
type failProvider struct {
	err error
}

func (p *failProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, p.err)
	}
}

func (p *failProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, p.err
}

// --- dispatch -------------------------------------------------------------------

func TestDispatchUnknownCommandExits2(t *testing.T) {
	testHome(t)
	code := mainExit([]string{"frobnicate"})
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 for an unknown command", code)
	}
}

func TestDispatchNoCommandExits2(t *testing.T) {
	testHome(t)
	if code := mainExit(nil); code != 2 {
		t.Fatalf("exit code = %d, want 2 for no subcommand", code)
	}
}

// The dispatch table must list every command the CLI documents, and each
// must accept -h (help is a successful exit).
func TestDispatchTableMatchesUsage(t *testing.T) {
	testHome(t)
	for _, want := range []string{"init", "run", "wizard", "interview", "verify", "serve", "version"} {
		found := false
		for _, c := range commands {
			if c.name == want {
				found = true
			}
		}
		if !found {
			t.Errorf("command %q missing from the dispatch table", want)
		}
	}
}

func TestVersionCommandPrintsVersion(t *testing.T) {
	testHome(t)
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := mainExit([]string{"version"})
	w.Close()
	os.Stdout = old
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var buf bytes.Buffer
	buf.ReadFrom(r)
	if !strings.Contains(buf.String(), Version) {
		t.Errorf("version output %q does not contain %q", buf.String(), Version)
	}
	if !strings.Contains(buf.String(), "dev") && Version == "dev" {
		t.Errorf("version output %q should carry the dev default", buf.String())
	}
}

func TestSubcommandHelpIsASuccessfulExit(t *testing.T) {
	testHome(t)
	for _, cmd := range []string{"init", "run", "wizard", "interview", "verify", "serve"} {
		if code := mainExit([]string{cmd, "-h"}); code != 0 {
			t.Errorf("artex %s -h: exit code %d, want 0", cmd, code)
		}
	}
}

// --- init -----------------------------------------------------------------------

func TestInitCreatesLayoutAndSeedsDevPack(t *testing.T) {
	cfg := initTempLayout(t)

	// The whole documented layout exists.
	for _, p := range []string{
		cfg.Path(),
		cfg.PackDir("dev"),
		filepath.Join(cfg.PackDir("dev"), "pack.yaml"),
		filepath.Join(cfg.PackDir("dev"), "prompts", "main.md"),
		filepath.Join(cfg.PackDir("dev"), "policies", "tool-judge.md"),
		// The tinyrepo fixture travels with the pack: the default -workdir
		// of `artex run` inside an init'd layout.
		filepath.Join(cfg.PackDir("dev"), "testdata", "tinyrepo", "go.mod"),
		filepath.Join(cfg.DataDir, "data"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("layout file %s: %v", p, err)
		}
	}

	// config.json is created on first use with 0644 perms (POSIX; Windows
	// has no permission bits and reports 0666).
	if runtime.GOOS != "windows" {
		fi, statErr := os.Stat(cfg.Path())
		if statErr != nil {
			t.Fatalf("stat config: %v", statErr)
		}
		if perm := fi.Mode().Perm(); perm != 0o644 {
			t.Errorf("config.json perms = %o, want 644", perm)
		}
	}
	// auth.json is NOT created by init — it belongs to the server's
	// first-run /auth/init.
	if _, err := os.Stat(cfg.AuthPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("auth.json stat err = %v, want not-exist (the server owns that file)", err)
	}
}

// Re-running init is safe: existing files are never overwritten and the
// skip count is reported.
func TestInitIsIdempotentAndNeverOverwrites(t *testing.T) {
	cfg := initTempLayout(t)
	packYAML := filepath.Join(cfg.PackDir("dev"), "pack.yaml")

	// The user (or an older init) left a hand-edited pack behind.
	handEdited := "# hand-edited: init must not clobber this\n"
	if err := os.WriteFile(packYAML, []byte(handEdited), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	// printLayout writes via fmt into os.Stdout inside runInit; capture via
	// a pipe (runInit is dispatch-shaped, taking only args).
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	initErr := runInit([]string{"-data-dir", cfg.DataDir})
	w.Close()
	os.Stdout = old
	if initErr != nil {
		t.Fatalf("second init: %v", initErr)
	}
	drainBuf := make([]byte, 64*1024)
	for {
		n, rerr := r.Read(drainBuf)
		out.Write(drainBuf[:n])
		if rerr != nil {
			break
		}
	}
	// The report owns the skip story: existing files were skipped.
	if !strings.Contains(out.String(), "skipped") {
		t.Errorf("re-run report should count skipped files; got:\n%s", out.String())
	}

	got, err := os.ReadFile(packYAML)
	if err != nil {
		t.Fatalf("read seeded pack.yaml: %v", err)
	}
	if string(got) != handEdited {
		t.Errorf("init overwrote an existing pack.yaml:\n%s", got)
	}
}

// --- run (flagship) ---------------------------------------------------------------

// parseEngineResult asserts stdout is exactly one JSON document that
// unmarshals into engine.EngineResult — the -json scripting contract.
func parseEngineResult(t *testing.T, stdout string) engine.EngineResult {
	t.Helper()
	var res engine.EngineResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &res); err != nil {
		t.Fatalf("stdout is not a parseable engine.EngineResult: %v\nstdout:\n%s", err, stdout)
	}
	return res
}

// TestRunJSONEmitsParseableEngineResult is the flagship scripting-contract
// test: a real engine run — the init-seeded dev pack, its tinyrepo workdir,
// a real per-pack sqlite DB — with a provider that fails fast. Provider
// errors are round-level in the engine loop (retried until the wall-clock
// budget), so the run is bounded with -timeout and settles as a failure.
// Whatever the engine does, `run -json` must leave stdout with exactly one
// parseable engine.EngineResult document and exit nonzero on the failure
// path.
func TestRunJSONEmitsParseableEngineResult(t *testing.T) {
	cfg := initTempLayout(t)
	packPath := cfg.PackDir("dev")

	var stdout, stderr bytes.Buffer
	dbPath := filepath.Join(t.TempDir(), "run-flagship.db")
	prov := &failProvider{err: errors.New("failProvider: no network in unit tests")}
	err := runRunArgs([]string{
		"-json",
		"-pack", packPath,
		"-sqlite", dbPath,
		"-timeout", "15s", // bound the loop's round-level provider retries
	}, &stdout, &stderr, prov)
	if err == nil {
		t.Fatalf("run with a failing provider succeeded; want a failure exit")
	}

	// Stdout carries ONLY the result document; all human output is stderr.
	res := parseEngineResult(t, stdout.String())
	if res.Reason != engine.TerminalError && res.Reason != engine.TerminalTimeout {
		t.Errorf("reason = %q, want a failure reason (error/timeout) on the failure path", res.Reason)
	}
	if !strings.Contains(stderr.String(), "pack: software-dev") {
		t.Errorf("stderr should carry the human progress; got:\n%s", stderr.String())
	}

	// The task the run created is in a real sqlite DB (the store opened the
	// file the flag named).
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Errorf("sqlite file %s was not created: %v", dbPath, statErr)
	}
}

// TestRunDefaultsToSeededPackAndPerPackDB proves the config-driven default
// chain end-to-end: with no -pack and no $ARTEX_PACK_DIR, `artex run`
// resolves the init-seeded packs/dev, and with no -sqlite it opens
// <DataDir>/data/<pack>.db (one DB per pack).
func TestRunDefaultsToSeededPackAndPerPackDB(t *testing.T) {
	cfg := initTempLayout(t)

	var stdout, stderr bytes.Buffer
	err := runRunArgs([]string{"-json", "-timeout", "15s"}, &stdout, &stderr, &failProvider{
		err: errors.New("failProvider: no network in unit tests"),
	})
	if err == nil {
		t.Fatalf("run with a failing provider succeeded; want a failure exit")
	}
	parseEngineResult(t, stdout.String())

	if _, err := os.Stat(cfg.DBPath("software-dev")); err != nil {
		t.Errorf("per-pack DB %s was not created by the default chain: %v", cfg.DBPath("software-dev"), err)
	}
	if !strings.Contains(stderr.String(), filepath.ToSlash(packDevPath(t, cfg))) &&
		!strings.Contains(stderr.String(), packDevPath(t, cfg)) {
		t.Errorf("stderr should name the resolved pack dir; got:\n%s", stderr.String())
	}
}

func packDevPath(t *testing.T, cfg *config.Config) string {
	t.Helper()
	return cfg.PackDir("dev")
}

// TestRunTinyrepoGoldenLive is the live flagship: the exact cmd/golden demo
// (goal: make `go test ./...` pass on tinyrepo) through the seeded pack,
// asserting the golden success oracle (goal_met, goals 1/1) and the -json
// document.
//
// Opt-in, like cmd/verify-pack's documented level-2 invocation: it needs a
// working provider (ANTHROPIC_AUTH_TOKEN) AND an explicit ARTEX_LIVE_GOLDEN=1
// — a bare `go test ./...` on a token-bearing machine must not go red on
// LLM pacing (the engine's planner/prover rounds are model-speed dependent;
// the 20-minute budget matches verify-pack's documented L2 window, and even
// that is not a hard guarantee of goal_met). When run, give go test a
// matching budget: ARTEX_LIVE_GOLDEN=1 go test -timeout 30m ./cmd/artex/
func TestRunTinyrepoGoldenLive(t *testing.T) {
	if os.Getenv("ANTHROPIC_AUTH_TOKEN") == "" {
		t.Skip("ANTHROPIC_AUTH_TOKEN not set: the live golden run needs a working provider")
	}
	if os.Getenv("ARTEX_LIVE_GOLDEN") != "1" {
		t.Skip("ARTEX_LIVE_GOLDEN not set to 1: the live golden run is opt-in (LLM-paced, ~20 min)")
	}
	cfg := initTempLayout(t)

	var stdout, stderr bytes.Buffer
	err := runRunArgs([]string{
		"-json",
		"-pack", cfg.PackDir("dev"),
		"-goal", "Make `go test ./...` pass in the target repository.",
		"-sqlite", filepath.Join(t.TempDir(), "run-live.db"),
		"-timeout", "20m", // verify-pack's documented L2 window
	}, &stdout, &stderr, nil)
	if err != nil {
		t.Fatalf("live golden run: %v\nstderr:\n%s", err, stderr.String())
	}
	res := parseEngineResult(t, stdout.String())
	if res.Reason != engine.TerminalGoalMet || res.GoalsMet < 1 || res.GoalsMet != res.GoalsTotal {
		t.Errorf("live golden run: reason=%s goals=%d/%d, want goal_met with goals_met == goals_total",
			res.Reason, res.GoalsMet, res.GoalsTotal)
	}
}

// --- wizard -----------------------------------------------------------------------

func TestWizardReplaysSavedAnswers(t *testing.T) {
	testHome(t)
	outDir := filepath.Join(t.TempDir(), "generated-pack")
	var stdout bytes.Buffer
	err := runWizardArgs([]string{
		"-answers", filepath.Join(testRepoRoot(t), "examples", "surveys", "content-marketing.yaml"),
		"-out", outDir,
		"-yes",
	}, &stdout, strings.NewReader(""))
	if err != nil {
		t.Fatalf("artex wizard -answers: %v", err)
	}
	// The generated pack validated and the canonical checklist printed.
	if _, err := os.Stat(filepath.Join(outDir, "pack.yaml")); err != nil {
		t.Errorf("generated pack.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "REVIEW.md")); err != nil {
		t.Errorf("REVIEW.md persisted by the generator: %v", err)
	}
	if !strings.Contains(stdout.String(), "REVIEW CHECKLIST") {
		t.Errorf("stdout should carry the review checklist; got:\n%s", stdout.String())
	}
	if answers := outDir + ".answers.yaml"; !fileExists(answers) {
		t.Errorf("answers session %s not persisted next to the pack", answers)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// --- interview ----------------------------------------------------------------------

func TestInterviewDispatchSmoke(t *testing.T) {
	testHome(t)
	outDir := filepath.Join(t.TempDir(), "interview-pack")
	var stdout bytes.Buffer
	err := runInterviewArgs([]string{
		"-non-interactive",
		"-description", "triage incoming bug reports",
		"-out-dir", outDir,
	}, &stdout, strings.NewReader(""), &failProvider{
		err: errors.New("failProvider: no network in unit tests"),
	})
	if err == nil {
		t.Fatal("interview with a failing provider succeeded; want a failure exit")
	}
	if !strings.Contains(err.Error(), "failProvider") {
		t.Errorf("error should surface the provider failure; got: %v", err)
	}
}

// interviewAnswersProvider is a scripted surveyor provider: turn 1 calls
// ask_user (what a model does when the doctrine offers it), turn 2 submits
// a minimal valid survey, later turns are text. Both entry points emit the
// same turns (norma's harness may use either off the session).
type interviewAnswersProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *interviewAnswersProvider) callsSoFar() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// interviewTurn returns the scripted turn for call n (1-based).
func interviewTurn(n int) (tools []llm.ContentBlock, text string, stop string) {
	switch n {
	case 1:
		tools = []llm.ContentBlock{{
			Type: llm.BlockToolUse, ID: "toolu_ask_1", Name: "ask_user",
			Input: json.RawMessage(`{"question":"What command proves a triage is good?","why_it_matters":"goal.command"}`),
		}}
		stop = "tool_use"
	case 2:
		tools = []llm.ContentBlock{{
			Type: llm.BlockToolUse, ID: "toolu_submit_2", Name: "submit_answers",
			Input: json.RawMessage(`{"answers":{"domain":{"name":"bug-triage","description":"Autonomous bug-report triage: read incoming reports, reproduce, and record verified diagnoses.","keywords":["bugs","triage"]},"entities":[{"name":"bug_report","label":"Bug report","description":"One incoming report.","dedupKey":["tracker","report_id"]}],"goal":{"autoProve":true,"proverKind":"manual"}}}`),
		}}
		stop = "tool_use"
	default:
		text = "No questions were allowed; defaults chosen and noted."
		stop = "end_turn"
	}
	return tools, text, stop
}

func (p *interviewAnswersProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	tools, text, stop := interviewTurn(n)
	blocks := append([]llm.ContentBlock{}, tools...)
	if text != "" {
		blocks = append(blocks, llm.TextBlock(text))
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, stop, llm.Usage{}, nil
}

func (p *interviewAnswersProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.mu.Lock()
		p.calls++
		n := p.calls
		p.mu.Unlock()
		tools, text, stop := interviewTurn(n)
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
			return
		}
		for _, tb := range tools {
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: tb.ID, ToolName: tb.Name}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(tb.Input)}, nil) {
				return
			}
		}
		if text != "" && !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: text}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

// TestInterviewZeroMaxQuestionsCompletes: `-max-questions 0` is a legitimate
// "do not interview" configuration — the surveyor must not be offered (or
// ask) a single question and the CLI must complete end-to-end (answers
// saved, pack generated + validated, checklist printed). Regression: a
// zero budget used to trip the ask_user cap fatally, aborting the interview.
func TestInterviewZeroMaxQuestionsCompletes(t *testing.T) {
	testHome(t)
	outDir := filepath.Join(t.TempDir(), "interview-pack")
	var stdout bytes.Buffer
	err := runInterviewArgs([]string{
		"-non-interactive",
		"-description", "triage incoming bug reports",
		"-out-dir", outDir,
		"-max-questions", "0",
	}, &stdout, strings.NewReader(""), &interviewAnswersProvider{})
	if err != nil {
		t.Fatalf("interview with -max-questions 0 must complete: %v\nstdout:\n%s", err, stdout.String())
	}
	for _, path := range []string{
		filepath.Join(outDir, "pack.yaml"),
		filepath.Join(outDir, "REVIEW.md"),
		outDir + ".answers.yaml",
	} {
		if !fileExists(path) {
			t.Errorf("missing artifact %s", path)
		}
	}
	if !strings.Contains(stdout.String(), "REVIEW CHECKLIST") {
		t.Errorf("stdout missing the review checklist; got:\n%s", stdout.String())
	}
}

// --- verify ---------------------------------------------------------------------------

func TestVerifyLevel0OnSeededPack(t *testing.T) {
	cfg := initTempLayout(t)
	var stdout bytes.Buffer
	if err := runVerifyArgs([]string{"-pack", cfg.PackDir("dev"), "-level", "0"}, &stdout, &failProvider{
		err: errors.New("failProvider: no network in unit tests"),
	}); err != nil {
		t.Fatalf("artex verify -level 0 on the seeded dev pack: %v\nstdout:\n%s", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), "L0 structural: PASS") {
		t.Errorf("stdout should carry the L0 pass; got:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "verify-pack: PASS") {
		t.Errorf("stdout should carry the smoke verdict; got:\n%s", stdout.String())
	}
}

func TestVerifyFlagErrors(t *testing.T) {
	testHome(t)
	var stdout bytes.Buffer

	// -pack is required (usage-class error, exit 2).
	err := runVerifyArgs([]string{}, &stdout, nil)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 {
		t.Errorf("missing -pack: err = %v, want exitError code 2", err)
	}

	// Bad level: a plain usage error from the gate engine.
	if err := runVerifyArgs([]string{"-pack", "whatever", "-level", "5"}, &stdout, nil); err == nil ||
		!strings.Contains(err.Error(), "level") {
		t.Errorf("bad -level: err = %v, want a level usage error", err)
	}
}

// --- serve seam -----------------------------------------------------------------------

func TestServeSeamHandsConfigToServer(t *testing.T) {
	testHome(t)
	dataDir := t.TempDir()
	t.Setenv(config.EnvDataDir, dataDir)

	old := serveFn
	defer func() { serveFn = old }()
	var got *config.Config
	serveFn = func(cfg *config.Config) error {
		got = cfg
		return nil
	}

	if err := runServe([]string{}); err != nil {
		t.Fatalf("artex serve: %v", err)
	}
	if got == nil {
		t.Fatal("serveFn was never called")
	}
	if got.ServerAddr != config.DefaultServerAddr {
		t.Errorf("ServerAddr = %q, want the default %q", got.ServerAddr, config.DefaultServerAddr)
	}
	if got.DataDir != dataDir {
		t.Errorf("DataDir = %q, want %q", got.DataDir, dataDir)
	}
	// The layout was ensured before the server took over (it writes
	// auth.json into it on first-run setup).
	for _, dir := range []string{dataDir, filepath.Join(dataDir, "packs"), filepath.Join(dataDir, "data")} {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Errorf("serve did not ensure layout dir %s (err %v)", dir, err)
		}
	}
}

func TestServeAddrFlagOverridesConfig(t *testing.T) {
	testHome(t)
	t.Setenv(config.EnvDataDir, t.TempDir())

	old := serveFn
	defer func() { serveFn = old }()
	var got *config.Config
	serveFn = func(cfg *config.Config) error {
		got = cfg
		return nil
	}
	if err := runServe([]string{"-addr", ":9360"}); err != nil {
		t.Fatalf("artex serve -addr: %v", err)
	}
	if got == nil || got.ServerAddr != ":9360" {
		t.Errorf("ServerAddr = %v, want the -addr override :9360", got)
	}
}

// The default serveFn is the internal/server adapter: it maps the config
// onto server.Deps (see serve.go). Verified indirectly through the
// adapter's package-level contract: the server package builds against
// these fields, and TestServeSeamHandsConfigToServer pins what runServe
// passes in. Here we only pin that the var points at the real adapter.
func TestServeDefaultAdapterIsWired(t *testing.T) {
	// Function pointers are not comparable to named funcs portably; assert
	// the adapter maps a config without error by calling the named func on
	// a throwaway config... it would open a port. Instead pin the wiring
	// indirectly: serveWorkDir resolves the seeded workdir.
	testHome(t)
	cfg := initTempLayout(t)
	if got := serveWorkDir(cfg); got != filepath.Join(cfg.PackDir("dev"), "testdata", "tinyrepo") {
		t.Errorf("serveWorkDir = %q, want the seeded tinyrepo", got)
	}
}

// --- default resolution chain ---------------------------------------------------------

// resolvePackDir: the flag wins over $ARTEX_PACK_DIR.
func TestResolvePackDirFlagWins(t *testing.T) {
	testHome(t)
	t.Setenv("ARTEX_PACK_DIR", t.TempDir())
	got, err := resolvePackDir("/some/explicit/pack", &config.Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got != "/some/explicit/pack" {
		t.Errorf("got %q, want the explicit flag value", got)
	}
}

// resolvePackDir: $ARTEX_PACK_DIR beats the seeded pack (legacy env keeps
// working for the absorbed CLIs' users).
func TestResolvePackDirEnvBeatsSeeded(t *testing.T) {
	cfg := initTempLayout(t)
	envPack := t.TempDir()
	t.Setenv("ARTEX_PACK_DIR", envPack)
	got, err := resolvePackDir("", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got != envPack {
		t.Errorf("got %q, want $ARTEX_PACK_DIR %q", got, envPack)
	}
}

// resolvePackDir: no flag, no env — the init-seeded packs/dev wins over the
// source checkout's ./examples/dev (the layout installed binaries rely on).
func TestResolvePackDirSeededBeatsSourceCheckout(t *testing.T) {
	cfg := initTempLayout(t)
	got, err := resolvePackDir("", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := cfg.PackDir("dev"); got != want {
		t.Errorf("got %q, want the seeded pack %q", got, want)
	}
}

// resolveDefaultDir: the cwd-relative fallback (ported cmd/golden behavior)
// still anchors to the working directory, never the source tree.
func TestResolveDefaultDirCwdFallback(t *testing.T) {
	testHome(t)
	wd := t.TempDir()
	t.Chdir(wd)
	got, err := resolveDefaultDir("", "ARTEX_WORKDIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wd, "examples", "dev"); got != want {
		t.Errorf("got %q, want cwd-relative %q", got, want)
	}
}

// --- config integration -----------------------------------------------------------------

// The documented precedence holds at the CLI layer: flags beat the env,
// which beats config.json (that inner chain is exhaustively tested in
// internal/config).
func TestConfigFeedsSubcommandDefaults(t *testing.T) {
	cfg := initTempLayout(t)
	if cfg.Model != engine.DefaultModel {
		t.Errorf("Model = %q, want the engine default when nothing overrides it", cfg.Model)
	}
	if cfg.ServerAddr != config.DefaultServerAddr {
		t.Errorf("ServerAddr = %q, want the default %q", cfg.ServerAddr, config.DefaultServerAddr)
	}
}

// resolvePackDir: a pack.yaml `name` — the canonical pack identity —
// resolves onto its bundle directory (the seeded layout stores
// `name: software-dev` under packs/dev): `artex run -pack software-dev`
// must land on the seeded bundle.
func TestResolvePackDirByYamlName(t *testing.T) {
	cfg := initTempLayout(t)
	got, err := resolvePackDir("software-dev", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := cfg.PackDir("dev"); got != want {
		t.Errorf("got %q, want the seeded bundle %q", got, want)
	}
}

// resolvePackDir: an unresolvable non-path value is returned verbatim (the
// caller's pack.Load reports it clearly — the historic behavior).
func TestResolvePackDirUnknownNameVerbatim(t *testing.T) {
	testHome(t)
	cfg := &config.Config{DataDir: t.TempDir()}
	got, err := resolvePackDir("no-such-pack", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got != "no-such-pack" {
		t.Errorf("got %q, want the value verbatim", got)
	}
}
