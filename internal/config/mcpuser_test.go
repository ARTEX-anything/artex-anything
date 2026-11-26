package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/artex-anything/artex-anything/pack"
)

// --- ${VAR} interpolation ---------------------------------------------------------

// ExpandEnvRefs expands only the ${VAR} form: bare $VAR and shell-style
// $1/$2 text pass through untouched, and an unset variable stays verbatim
// (the caller decides whether that is an error).
func TestExpandEnvRefs(t *testing.T) {
	lookup := func(name string) (string, bool) {
		switch name {
		case "TOKEN":
			return "sekret", true
		case "EMPTY":
			return "", true // set-but-empty expands (unset is the error case)
		}
		return "", false
	}
	cases := []struct{ in, want string }{
		{"${TOKEN}", "sekret"},
		{"https://api.example.com/sse?Authorization=${TOKEN}", "https://api.example.com/sse?Authorization=sekret"},
		{"Bearer ${TOKEN}:${EMPTY}", "Bearer sekret:"},
		{"$TOKEN", "$TOKEN"}, // bare form never expands (deterministic)
		{"cost $5 and ${TOKEN}", "cost $5 and sekret"},
		{"${MISSING}", "${MISSING}"}, // unset stays verbatim
		{"${1 WRONG}", "${1 WRONG}"}, // non-identifier: not a reference
		{"{{var}}", "{{var}}"},       // prompt namespace untouched (two namespaces rule)
		{"", ""},
	}
	for _, c := range cases {
		if got := ExpandEnvRefs(c.in, lookup); got != c.want {
			t.Errorf("ExpandEnvRefs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// nil lookup falls back to the process environment.
	t.Setenv("ARTEX_CONFIG_TEST_VIA_NIL", "from-env")
	if got := ExpandEnvRefs("x${ARTEX_CONFIG_TEST_VIA_NIL}y", nil); got != "xfrom-envy" {
		t.Errorf("nil lookup = %q", got)
	}
}

// EnvRefs lists referenced names in first-appearance order, deduplicated.
func TestEnvRefs(t *testing.T) {
	got := EnvRefs("a ${B} c ${A} ${B} ${D_X} $plain ${bad name}")
	want := []string{"B", "A", "D_X"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("EnvRefs = %v, want %v", got, want)
	}
	if refs := EnvRefs("no refs here"); len(refs) != 0 {
		t.Errorf("EnvRefs(no refs) = %v", refs)
	}
}

// ExpandMCPServerSpec expands url/command/args/env values and never mutates
// the input spec; an unset variable fails naming the variable, the server,
// and the field.
func TestExpandMCPServerSpec(t *testing.T) {
	t.Setenv("ART_EXP_TOK", "tok-1")
	spec := pack.MCPServerSpec{
		Name:      "zai",
		Transport: "sse",
		URL:       "https://api.example.com/sse?Authorization=${ART_EXP_TOK}",
		Command:   "run-${ART_EXP_TOK}",
		Args:      []string{"--t", "${ART_EXP_TOK}", "plain"},
		Env:       map[string]string{"Authorization": "Bearer ${ART_EXP_TOK}", "X-Static": "${ART_MISSING}"},
	}
	got, err := ExpandMCPServerSpec(spec)
	if err == nil {
		t.Fatalf("ExpandMCPServerSpec succeeded, want unset-var error: %+v", got)
	}
	if !strings.Contains(err.Error(), "environment variable ART_MISSING not set") ||
		!strings.Contains(err.Error(), `referenced in mcp server "zai"`) ||
		!strings.Contains(err.Error(), "env X-Static") {
		t.Errorf("error = %v, want named variable/server/field", err)
	}
	// The input spec is unchanged (templates preserved).
	if spec.URL != "https://api.example.com/sse?Authorization=${ART_EXP_TOK}" {
		t.Errorf("input spec mutated: %q", spec.URL)
	}

	spec.Env = map[string]string{"Authorization": "Bearer ${ART_EXP_TOK}"}
	got, err = ExpandMCPServerSpec(spec)
	if err != nil {
		t.Fatalf("ExpandMCPServerSpec: %v", err)
	}
	if got.URL != "https://api.example.com/sse?Authorization=tok-1" {
		t.Errorf("url = %q", got.URL)
	}
	if got.Command != "run-tok-1" || !reflect.DeepEqual(got.Args, []string{"--t", "tok-1", "plain"}) {
		t.Errorf("command/args = %q %v", got.Command, got.Args)
	}
	if got.Env["Authorization"] != "Bearer tok-1" {
		t.Errorf("env = %v", got.Env)
	}
}

// A stdio server with an unset var in an arg fails the same way.
func TestExpandMCPServerSpecUnsetArg(t *testing.T) {
	spec := pack.MCPServerSpec{
		Name: "local", Transport: "stdio", Command: "npx",
		Args: []string{"-y", "srv", "--key=${ART_MISSING_ARG}"},
	}
	_, err := ExpandMCPServerSpec(spec)
	if err == nil || !strings.Contains(err.Error(), "ART_MISSING_ARG not set (referenced in mcp server \"local\" args)") {
		t.Errorf("err = %v", err)
	}
}

// --- registry file -----------------------------------------------------------------

// The z.ai motivating example round-trips: the dotted name is legal, roles
// survive, and the ${VAR} template is stored verbatim on load AND on save.
func TestUserRegistryZaiExampleRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp_servers.json")
	// Absent file ⇒ empty registry (back-compat: no registry yet).
	servers, err := LoadUserMCPServers(path)
	if err != nil || len(servers) != 0 {
		t.Fatalf("absent load = %v, %v", servers, err)
	}

	spec := pack.MCPServerSpec{
		Name:      "z.ai-web-search-sse",
		Transport: pack.MCPTransportSSE,
		URL:       "https://api.z.ai/api/mcp/web_search/sse?Authorization=${ANTHROPIC_AUTH_TOKEN}",
		Enabled:   true,
	}
	if err := UpsertUserMCPServer(path, spec.Name, spec); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	servers, err = LoadUserMCPServers(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got, ok := servers["z.ai-web-search-sse"]
	if !ok {
		t.Fatalf("registry = %+v, want z.ai-web-search-sse", servers)
	}
	if got.Transport != pack.MCPTransportSSE || got.URL != spec.URL || !got.Enabled {
		t.Errorf("spec = %+v", got)
	}
	// The file stores the TEMPLATE, never an expanded value.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "${ANTHROPIC_AUTH_TOKEN}") {
		t.Errorf("file lost the template: %s", raw)
	}
	if strings.Contains(string(raw), "Bearer real") {
		t.Errorf("file contains an expanded secret: %s", raw)
	}
	// Raw JSON shape check: mcpServers envelope, roles field tolerated.
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.MCPServers) != 1 {
		t.Fatalf("envelope = %s (%v)", raw, err)
	}
}

// Roles scope and headers/env merge round-trip; a second upsert preserves
// the first entry (whole-registry persistence).
func TestUserRegistryRolesAndUpsert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp_servers.json")
	if err := UpsertUserMCPServer(path, "scoped", pack.MCPServerSpec{
		Transport: pack.MCPTransportStdio, Command: "npx", Args: []string{"-y", "srv"},
		Env: map[string]string{"K": "v"}, Roles: []string{"worker"}, Enabled: true,
	}); err != nil {
		t.Fatalf("upsert scoped: %v", err)
	}
	if err := UpsertUserMCPServer(path, "web", pack.MCPServerSpec{
		Transport: pack.MCPTransportHTTP, URL: "https://mcp.example.com/mcp",
		Env: map[string]string{"Authorization": "Bearer x", "X-A": "1"}, Enabled: true,
	}); err != nil {
		t.Fatalf("upsert web: %v", err)
	}
	servers, err := LoadUserMCPServers(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(servers) != 2 {
		t.Fatalf("registry = %+v, want 2 servers", servers)
	}
	if got := servers["scoped"]; !reflect.DeepEqual(got.Roles, []string{"worker"}) || got.Command != "npx" {
		t.Errorf("scoped = %+v", got)
	}
	if got := servers["web"]; got.Env["Authorization"] != "Bearer x" || got.Env["X-A"] != "1" {
		t.Errorf("web env = %v", got.Env)
	}

	// Disabled persists (Enabled false must not be lost as "default true").
	if err := UpsertUserMCPServer(path, "off", pack.MCPServerSpec{
		Transport: pack.MCPTransportStdio, Command: "noop", Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	servers, _ = LoadUserMCPServers(path)
	if servers["off"].Enabled {
		t.Errorf("enabled=false did not persist: %+v", servers["off"])
	}
}

// Validation mirrors the mcp.json rules: bad names, unknown transports,
// command-xor-url, absolute-url enforcement, duplicate JSON keys.
func TestUserRegistryValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp_servers.json")
	bad := []struct {
		name string
		spec pack.MCPServerSpec
	}{
		{"1bad", pack.MCPServerSpec{Transport: "http", URL: "https://x.example.com"}},
		{"has space", pack.MCPServerSpec{Transport: "http", URL: "https://x.example.com"}},
		{"noport", pack.MCPServerSpec{Transport: "stdio", Command: "x", URL: "http://x"}},
		{"both", pack.MCPServerSpec{Transport: "stdio", Command: "x", URL: "https://x.example.com"}},
		{"neither", pack.MCPServerSpec{}},
		{"badtransport", pack.MCPServerSpec{Transport: "pigeon", Command: "x"}},
		{"relative", pack.MCPServerSpec{Transport: "http", URL: "/relative/path"}},
		{"ftps", pack.MCPServerSpec{Transport: "http", URL: "ftps://x.example.com"}},
	}
	for _, c := range bad {
		if err := UpsertUserMCPServer(path, c.name, c.spec); err == nil {
			t.Errorf("upsert %q succeeded, want validation error", c.name)
		}
	}
	// Transport inference: command ⇒ stdio, url ⇒ http, explicit wins.
	if err := UpsertUserMCPServer(path, "infer-cmd", pack.MCPServerSpec{Command: "x", Enabled: true}); err != nil {
		t.Errorf("infer command: %v", err)
	}
	if err := UpsertUserMCPServer(path, "legacy", pack.MCPServerSpec{URL: "https://x.example.com/sse", Transport: pack.MCPTransportSSE, Enabled: true}); err != nil {
		t.Errorf("legacy sse: %v", err)
	}
	servers, _ := LoadUserMCPServers(path)
	if servers["infer-cmd"].Transport != pack.MCPTransportStdio || servers["legacy"].Transport != pack.MCPTransportSSE {
		t.Errorf("inference = %+v", servers)
	}

	// Duplicate keys in a hand-edited file are an error (json would silently
	// keep the last).
	dup := filepath.Join(t.TempDir(), "mcp_servers.json")
	body := `{"mcpServers":{"a":{"url":"https://a.example.com"},"a":{"url":"https://b.example.com"}}}`
	if err := os.WriteFile(dup, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserMCPServers(dup); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Errorf("duplicate-key load err = %v", err)
	}

	// Malformed JSON is an error, not an empty registry.
	mal := filepath.Join(t.TempDir(), "mcp_servers.json")
	if err := os.WriteFile(mal, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserMCPServers(mal); err == nil {
		t.Error("malformed load succeeded")
	}
}

// Delete removes one entry and persists; unknown names are a 404-shaped
// error.
func TestUserRegistryDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp_servers.json")
	if err := UpsertUserMCPServer(path, "a", pack.MCPServerSpec{Command: "x", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := UpsertUserMCPServer(path, "b", pack.MCPServerSpec{Command: "y", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := DeleteUserMCPServer(path, "a"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := DeleteUserMCPServer(path, "a"); err == nil {
		t.Error("second delete succeeded, want unknown-name error")
	}
	servers, _ := LoadUserMCPServers(path)
	if _, ok := servers["a"]; ok || len(servers) != 1 {
		t.Errorf("registry after delete = %+v", servers)
	}
}

// Save is atomic: no temp files left behind, and a re-save over an existing
// registry replaces the whole document.
func TestUserRegistryAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp_servers.json")
	for i := 0; i < 3; i++ {
		name := pack.MCPServerSpec{Command: "x", Enabled: true}
		if err := UpsertUserMCPServer(path, "srv", name); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
	servers, err := LoadUserMCPServers(path)
	if err != nil || len(servers) != 1 {
		t.Fatalf("registry after 3 identical upserts = %v (%v)", servers, err)
	}
}

// MCPServersPath pins the documented location.
func TestMCPServersPath(t *testing.T) {
	c := &Config{DataDir: "/data"}
	if got, want := c.MCPServersPath(), filepath.Join("/data", "mcp_servers.json"); got != want {
		t.Errorf("MCPServersPath = %q, want %q", got, want)
	}
}
