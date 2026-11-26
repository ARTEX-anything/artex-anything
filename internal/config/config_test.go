package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/artex-anything/artex-anything/engine"
)

// testHome isolates the home-directory resolution: HOME (checked first, on
// Windows too — Git Bash and CI shells set it) points at a fresh temp dir.
func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // never let the native Windows variable win in tests
	return home
}

// clearEnv removes every ARTEX_* variable Load consults, so a test observes
// exactly the layer it manipulates.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{EnvDataDir, EnvModel, EnvBaseURL, EnvServerAddr} {
		t.Setenv(key, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	testHome(t)
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := filepath.Join(filepath.Join(os.Getenv("HOME"), ".artex")); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if cfg.Model != engine.DefaultModel {
		t.Errorf("Model = %q, want the engine default %q", cfg.Model, engine.DefaultModel)
	}
	if cfg.ServerAddr != DefaultServerAddr {
		t.Errorf("ServerAddr = %q, want %q", cfg.ServerAddr, DefaultServerAddr)
	}
	if cfg.BaseURL != "" {
		t.Errorf("BaseURL = %q, want empty (provider default endpoint)", cfg.BaseURL)
	}
}

// The documented precedence chain: defaults < config.json < env.
func TestPrecedenceFileOverDefaults(t *testing.T) {
	home := testHome(t)
	clearEnv(t)
	dataDir := filepath.Join(home, ".artex")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileCfg := Config{Model: "file-model", BaseURL: "https://file.example", ServerAddr: ":9999"}
	b, _ := json.Marshal(fileCfg)
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Model != "file-model" {
		t.Errorf("Model = %q, want the file's value", cfg.Model)
	}
	if cfg.BaseURL != "https://file.example" {
		t.Errorf("BaseURL = %q, want the file's value", cfg.BaseURL)
	}
	if cfg.ServerAddr != ":9999" {
		t.Errorf("ServerAddr = %q, want the file's value", cfg.ServerAddr)
	}
	if cfg.DataDir != dataDir {
		t.Errorf("DataDir = %q, want the default (file left it unset)", cfg.DataDir)
	}
}

func TestPrecedenceEnvOverFile(t *testing.T) {
	home := testHome(t)
	clearEnv(t)
	dataDir := filepath.Join(home, ".artex")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileCfg := Config{Model: "file-model", ServerAddr: ":9999"}
	b, _ := json.Marshal(fileCfg)
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	altDir := t.TempDir()
	t.Setenv(EnvDataDir, altDir)
	t.Setenv(EnvModel, "env-model")
	t.Setenv(EnvServerAddr, ":7777")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DataDir != altDir {
		t.Errorf("DataDir = %q, want the env value (env beats file)", cfg.DataDir)
	}
	if cfg.Model != "env-model" {
		t.Errorf("Model = %q, want the env value (env beats file's %q)", cfg.Model, "file-model")
	}
	if cfg.ServerAddr != ":7777" {
		t.Errorf("ServerAddr = %q, want the env value", cfg.ServerAddr)
	}
	// BaseURL had no env override: the file layer still applies underneath.
	if cfg.BaseURL != "" {
		t.Errorf("BaseURL = %q, want empty", cfg.BaseURL)
	}
}

// ARTEX_DATA_DIR relocates the config file itself: the file is read from
// inside the relocated data directory.
func TestEnvDataDirRelocatesConfigFile(t *testing.T) {
	testHome(t)
	clearEnv(t)
	altDir := t.TempDir()
	b, _ := json.Marshal(Config{Model: "relocated-model"})
	if err := os.WriteFile(filepath.Join(altDir, "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvDataDir, altDir)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Model != "relocated-model" {
		t.Errorf("Model = %q, want the value from the relocated config.json", cfg.Model)
	}
	if cfg.Path() != filepath.Join(altDir, "config.json") {
		t.Errorf("Path = %q, want it inside the relocated data dir", cfg.Path())
	}
}

// Windows resolution: USERPROFILE is honored when HOME is unset (native
// cmd/PowerShell shells), while HOME wins when both are set.
func TestWindowsHomeResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", "") // native Windows shells have no HOME
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := filepath.Join(home, ".artex"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want USERPROFILE-based %q", cfg.DataDir, want)
	}

	both := t.TempDir()
	t.Setenv("HOME", both)
	cfg2, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := filepath.Join(both, ".artex"); cfg2.DataDir != want {
		t.Errorf("DataDir = %q, want HOME-based %q (HOME wins over USERPROFILE)", cfg2.DataDir, want)
	}
}

func TestSaveLoadRoundtrip(t *testing.T) {
	testHome(t)
	clearEnv(t)
	dataDir := t.TempDir()
	t.Setenv(EnvDataDir, dataDir)

	want := &Config{DataDir: dataDir, Model: "roundtrip-model", BaseURL: "https://rt.example", ServerAddr: ":9100"}
	if err := want.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.DataDir != want.DataDir || got.Model != want.Model ||
		got.BaseURL != want.BaseURL || got.ServerAddr != want.ServerAddr {
		t.Errorf("roundtrip mismatch: got %+v, want %+v", got, want)
	}

	// 0644 on the config file (readable, not executable). Windows has no
	// POSIX permission bits: os.WriteFile's perm is advisory there and
	// Mode().Perm() reports 0666 regardless.
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(want.Path())
		if err != nil {
			t.Fatalf("Stat config: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0o644 {
			t.Errorf("config perms = %o, want 644", perm)
		}
	}
}

// A malformed config file must fail loudly, not silently degrade to
// defaults.
func TestMalformedConfigFileIsAnError(t *testing.T) {
	testHome(t)
	clearEnv(t)
	dataDir := t.TempDir()
	t.Setenv(EnvDataDir, dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("Load succeeded on malformed config.json; want an error")
	}
}

func TestEnsureDirsCreatesLayout(t *testing.T) {
	testHome(t)
	clearEnv(t)
	cfg := &Config{DataDir: filepath.Join(t.TempDir(), "artex"), ServerAddr: DefaultServerAddr}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	// Idempotent.
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs (second call): %v", err)
	}
	for _, dir := range []string{cfg.DataDir, cfg.PacksDir(), filepath.Join(cfg.DataDir, "data")} {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Errorf("dir %s: stat err %v, want a directory", dir, err)
		}
	}
}

func TestPathHelpers(t *testing.T) {
	cfg := &Config{DataDir: filepath.Join("root", ".artex")}
	if got, want := cfg.PacksDir(), filepath.Join("root", ".artex", "packs"); got != want {
		t.Errorf("PacksDir = %q, want %q", got, want)
	}
	if got, want := cfg.PackDir("dev"), filepath.Join("root", ".artex", "packs", "dev"); got != want {
		t.Errorf("PackDir(dev) = %q, want %q", got, want)
	}
	if got, want := cfg.DBPath("dev"), filepath.Join("root", ".artex", "data", "dev.db"); got != want {
		t.Errorf("DBPath(dev) = %q, want %q (one DB per pack, under data/)", got, want)
	}
	if got, want := cfg.AuthPath(), filepath.Join("root", ".artex", "auth.json"); got != want {
		t.Errorf("AuthPath = %q, want %q", got, want)
	}
	if got, want := cfg.Path(), filepath.Join("root", ".artex", "config.json"); got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
}

// A missing config file is not an error: first use runs before `artex init`
// ever wrote one.
func TestMissingConfigFileIsNotAnError(t *testing.T) {
	testHome(t)
	clearEnv(t)
	t.Setenv(EnvDataDir, t.TempDir())
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with no config.json: %v", err)
	}
	if cfg.Model != engine.DefaultModel {
		t.Errorf("Model = %q, want the engine default", cfg.Model)
	}
}

// SetLLM persists model/base_url to a config file, preserving fields the
// Config struct does not model (hand-edited configs survive the update).
func TestSetLLMPreservesUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	handEdited := "{\n  \"model\": \"old\",\n  \"custom\": {\"a\": 1},\n  \"server_addr\": \":9999\"\n}\n"
	if err := os.WriteFile(path, []byte(handEdited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetLLM(path, "new-model", "http://x"); err != nil {
		t.Fatalf("SetLLM: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("parse %s: %v", b, err)
	}
	if raw["model"] != "new-model" || raw["base_url"] != "http://x" {
		t.Errorf("config = %s, want the persisted model/base_url", b)
	}
	if raw["custom"] == nil || raw["server_addr"] != ":9999" {
		t.Errorf("config = %s, want unknown fields preserved", b)
	}
}

// SetLLM on a missing file creates it (create-on-first-use), and Load reads
// the persisted model back.
func TestSetLLMCreateAndLoadRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "config.json")
	if err := SetLLM(path, "m1", ""); err != nil {
		t.Fatalf("SetLLM: %v", err)
	}
	t.Setenv(EnvDataDir, dataDir)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "m1" || cfg.BaseURL != "" {
		t.Errorf("Load = model %q base_url %q, want m1/empty", cfg.Model, cfg.BaseURL)
	}
}

// SetLLM validates the model non-empty, and an empty base_url clears the
// override (explicit set, not merge-non-empty).
func TestSetLLMValidationAndClearing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := SetLLM(path, "   ", ""); err == nil {
		t.Errorf("empty model accepted")
	}
	if err := SetLLM(path, "m", "http://x"); err != nil {
		t.Fatal(err)
	}
	if err := SetLLM(path, "m", ""); err != nil {
		t.Fatalf("SetLLM clear: %v", err)
	}
	b, _ := os.ReadFile(path)
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw["base_url"].(string); !ok || v != "" {
		t.Errorf("base_url = %v (%s), want explicit empty string", raw["base_url"], b)
	}
}
