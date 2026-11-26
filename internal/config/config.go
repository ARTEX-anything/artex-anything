// Package config resolves the artex configuration: the data directory
// layout, model defaults, and server address, from a documented precedence
// chain.
//
// Precedence (lowest wins first, highest last):
//
//  1. built-in defaults (DataDir ~/.artex, Model engine.DefaultModel,
//     ServerAddr ":8787"; BaseURL empty = the provider default endpoint)
//  2. <DataDir>/config.json — the on-disk config file
//  3. environment variables (ARTEX_DATA_DIR, ARTEX_MODEL, ARTEX_BASE_URL,
//     ARTEX_SERVER_ADDR)
//  4. command-line flags — applied by each cmd/artex subcommand after
//     config.Load returns
//
// Secrets never live in the config file: API keys stay environment-only
// (ANTHROPIC_AUTH_TOKEN), and the server's auth material lives in the
// auth.json file written by its first-run /auth/init endpoint (AuthPath).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/artex-anything/artex-anything/engine"
)

// Environment variables understood by Load, and the legacy ones the
// absorbed CLIs (cmd/golden, cmd/verify-pack) still resolve.
const (
	// EnvDataDir overrides the data directory (beats config.json).
	EnvDataDir = "ARTEX_DATA_DIR"
	// EnvModel selects the model (beats config.json's Model).
	EnvModel = "ARTEX_MODEL"
	// EnvBaseURL overrides the LLM endpoint (beats config.json's BaseURL).
	EnvBaseURL = "ARTEX_BASE_URL"
	// EnvServerAddr overrides the artex serve listen address.
	EnvServerAddr = "ARTEX_SERVER_ADDR"
)

// DefaultServerAddr is the listen address for `artex serve`.
const DefaultServerAddr = ":8787"

// Config is the resolved artex configuration.
type Config struct {
	// DataDir is the artex data directory: config.json, packs/, data/,
	// auth.json live under it. Default ~/.artex.
	DataDir string `json:"data_dir,omitempty"`
	// Model is the default model id for engine runs.
	Model string `json:"model,omitempty"`
	// BaseURL overrides the LLM endpoint (empty = provider default).
	BaseURL string `json:"base_url,omitempty"`
	// ServerAddr is the `artex serve` listen address.
	ServerAddr string `json:"server_addr,omitempty"`
}

// HomeDir resolves the user's home directory: $HOME first (set in Git Bash
// and most CI shells on Windows too), then $USERPROFILE (the native Windows
// variable), then os.UserHomeDir. The explicit env order makes the
// resolution testable and identical across MSYS/native shells.
func HomeDir() (string, error) {
	for _, key := range []string{"HOME", "USERPROFILE"} {
		if h := strings.TrimSpace(os.Getenv(key)); h != "" {
			return h, nil
		}
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolving home directory: %w", err)
	}
	return h, nil
}

// DefaultDir returns the default data directory: ~/.artex.
func DefaultDir() (string, error) {
	home, err := HomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".artex"), nil
}

// Default returns the built-in defaults with no file or env applied.
func Default() (*Config, error) {
	dir, err := DefaultDir()
	if err != nil {
		return nil, err
	}
	return &Config{
		DataDir:    dir,
		Model:      engine.DefaultModel,
		ServerAddr: DefaultServerAddr,
	}, nil
}

// Load resolves the configuration: defaults, then the config file under the
// resolved data directory, then the environment. It never creates anything
// (use EnsureDirs/Save for that); a missing config file is not an error.
func Load() (*Config, error) {
	cfg, err := Default()
	if err != nil {
		return nil, err
	}
	// The data directory resolves before the file read: the config file
	// lives inside the data directory, and ARTEX_DATA_DIR relocates both.
	if env := strings.TrimSpace(os.Getenv(EnvDataDir)); env != "" {
		cfg.DataDir = env
	}
	if err := cfg.applyFile(); err != nil {
		return nil, err
	}
	cfg.applyEnv()
	return cfg, nil
}

// Path is the config file location: <DataDir>/config.json.
func (c *Config) Path() string { return filepath.Join(c.DataDir, "config.json") }

// PacksDir is where domain packs live: <DataDir>/packs.
func (c *Config) PacksDir() string { return filepath.Join(c.DataDir, "packs") }

// PackDir is one pack's directory: <DataDir>/packs/<name>.
func (c *Config) PackDir(name string) string { return filepath.Join(c.PacksDir(), name) }

// DBPath is the per-pack engine database (one DB per pack: the schema is
// pack-generated): <DataDir>/data/<pack>.db.
func (c *Config) DBPath(packName string) string {
	return filepath.Join(c.DataDir, "data", packName+".db")
}

// AuthPath is the server's auth material file (JWT secret, setup-password
// hash), created 0600 by the first-run POST /api/auth/init — the server owns
// the format and the write; this is only the location.
func (c *Config) AuthPath() string { return filepath.Join(c.DataDir, "auth.json") }

// EnsureDirs creates the data-directory layout (data dir, packs/, data/)
// and returns any error verbatim. It is idempotent.
func (c *Config) EnsureDirs() error {
	for _, dir := range []string{c.DataDir, c.PacksDir(), filepath.Join(c.DataDir, "data")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("config: creating %s: %w", dir, err)
		}
	}
	return nil
}

// Save persists the config to <DataDir>/config.json with 0644 perms
// (create-on-first-use: callers run EnsureDirs first).
func (c *Config) Save() error {
	if err := c.EnsureDirs(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(c.Path(), b, 0o644)
}

// SetLLM persists the effective LLM endpoint selection — model (required,
// non-empty) and base_url (empty clears the override; the provider default
// endpoint applies) — to the config file at path (conventionally
// <DataDir>/config.json). Fields the Config struct does not model (unknown
// keys, hand edits) are preserved: the update overlays only the two known
// keys onto the raw document. The caller creates the directory (EnsureDirs).
func SetLLM(path, model, baseURL string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return errors.New("config: model must not be empty")
	}
	baseURL = strings.TrimSpace(baseURL)

	b, err := os.ReadFile(path)
	var raw map[string]any
	switch {
	case errors.Is(err, os.ErrNotExist):
		raw = map[string]any{}
	case err != nil:
		return fmt.Errorf("config: reading %s: %w", path, err)
	default:
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("config: parsing %s: %w", path, err)
		}
	}
	if raw == nil {
		raw = map[string]any{}
	}
	// Explicit set (even to "") so a PUT can clear an override, unlike the
	// merge-non-empty semantics Load applies when reading back.
	raw["model"] = model
	raw["base_url"] = baseURL

	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encoding %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("config: creating %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	return nil
}

// applyFile merges the config file into c: every non-empty field in the
// file overrides the current value (which started as the default, so the
// file sits between defaults and env). A missing file is a no-op; malformed
// JSON is an error — a typoed config must not silently degrade to defaults.
func (c *Config) applyFile() error {
	b, err := os.ReadFile(c.Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: reading %s: %w", c.Path(), err)
	}
	var file Config
	if err := json.Unmarshal(b, &file); err != nil {
		return fmt.Errorf("config: parsing %s: %w", c.Path(), err)
	}
	c.mergeNonEmpty(&file)
	return nil
}

// applyEnv applies the ARTEX_* environment variables over c.
func (c *Config) applyEnv() {
	c.mergeNonEmpty(&Config{
		DataDir:    os.Getenv(EnvDataDir),
		Model:      os.Getenv(EnvModel),
		BaseURL:    os.Getenv(EnvBaseURL),
		ServerAddr: os.Getenv(EnvServerAddr),
	})
}

// mergeNonEmpty copies every non-blank field of o over c.
func (c *Config) mergeNonEmpty(o *Config) {
	if s := strings.TrimSpace(o.DataDir); s != "" {
		c.DataDir = s
	}
	if s := strings.TrimSpace(o.Model); s != "" {
		c.Model = s
	}
	if s := strings.TrimSpace(o.BaseURL); s != "" {
		c.BaseURL = s
	}
	if s := strings.TrimSpace(o.ServerAddr); s != "" {
		c.ServerAddr = s
	}
}
