package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeMCPJSON adds an mcp.json to a pack dir.
func writeMCPJSON(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// loadPack loads the pack at dir (Load parses pack.yaml + mcp.json).
func loadPack(t *testing.T, dir string) *Pack {
	t.Helper()
	p, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return p
}

// wantLoadErr asserts Load fails with an error containing want.
func wantLoadErr(t *testing.T, dir, want string) {
	t.Helper()
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Load err = %v, want substring %q", err, want)
	}
}

func TestMCPLoadAbsent(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	p := loadPack(t, dir)
	if len(p.MCPServers) != 0 {
		t.Fatalf("MCPServers = %v, want empty (back-compat: no mcp.json)", p.MCPServers)
	}
}

func TestMCPLoadStdioInferred(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	writeMCPJSON(t, dir, `{"mcpServers":{"repo-index":{"command":"./bin/indexer","args":["--port","9"],"env":{"IDX_TOKEN":"t"}}}}`)
	p := loadPack(t, dir)
	s, ok := p.MCPServers["repo-index"]
	if !ok {
		t.Fatal("server missing")
	}
	if s.Transport != MCPTransportStdio {
		t.Errorf("transport = %q, want stdio (command present)", s.Transport)
	}
	if s.Command != "./bin/indexer" || len(s.Args) != 2 {
		t.Errorf("command/args = %q %v", s.Command, s.Args)
	}
	if s.Env["IDX_TOKEN"] != "t" {
		t.Errorf("env = %v", s.Env)
	}
	if !s.Enabled {
		t.Error("enabled should default to true")
	}
}

func TestMCPLoadHTTPAndSSEOverride(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	writeMCPJSON(t, dir, `{"mcpServers":{
		"web":{"url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer tok"}},
		"legacy":{"url":"https://old.example.com/sse","type":"sse"},
		"explicit":{"command":"x","transport":"stdio"}
	}}`)
	p := loadPack(t, dir)
	web := p.MCPServers["web"]
	if web.Transport != MCPTransportHTTP {
		t.Errorf("web transport = %q, want http (url present)", web.Transport)
	}
	// headers is the explicit HTTP spelling and lands on Env.
	if web.Env["Authorization"] != "Bearer tok" {
		t.Errorf("web headers = %v", web.Env)
	}
	if p.MCPServers["legacy"].Transport != MCPTransportSSE {
		t.Errorf("legacy transport = %q, want sse (type override)", p.MCPServers["legacy"].Transport)
	}
	if p.MCPServers["explicit"].Transport != MCPTransportStdio {
		t.Errorf("explicit transport = %q", p.MCPServers["explicit"].Transport)
	}
}

func TestMCPLoadEnvMergedUnderHeaders(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	writeMCPJSON(t, dir, `{"mcpServers":{"w":{"url":"https://x/mcp","env":{"Authorization":"Bearer env","X-A":"1"},"headers":{"Authorization":"Bearer hdr"}}}}`)
	p := loadPack(t, dir)
	env := p.MCPServers["w"].Env
	if env["Authorization"] != "Bearer hdr" {
		t.Errorf("headers must win over env: %v", env)
	}
	if env["X-A"] != "1" {
		t.Errorf("env keys must survive the merge: %v", env)
	}
}

func TestMCPLoadDisabled(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	writeMCPJSON(t, dir, `{"mcpServers":{"off":{"command":"x","enabled":false}}}`)
	p := loadPack(t, dir)
	if p.MCPServers["off"].Enabled {
		t.Error("enabled:false not honored")
	}
}

func TestMCPLoadErrors(t *testing.T) {
	t.Run("malformed json", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers": {`)
		wantLoadErr(t, dir, "parsing mcp.json")
	})
	t.Run("duplicate server name", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"command":"x"},"a":{"command":"y"}}}`)
		wantLoadErr(t, dir, `duplicate key "a"`)
	})
	t.Run("neither command nor url", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"args":["x"]}}}`)
		wantLoadErr(t, dir, `server "a": needs command (stdio) or url`)
	})
	t.Run("command and url both set", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"command":"x","url":"https://x/mcp"}}}`)
		wantLoadErr(t, dir, "mutually exclusive")
	})
	t.Run("stdio without command", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"transport":"stdio","url":"https://x"}}}`)
		wantLoadErr(t, dir, "transport stdio requires command")
	})
	t.Run("http without url", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"transport":"http"}}}`)
		wantLoadErr(t, dir, "transport http requires url")
	})
	t.Run("unknown transport", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"command":"x","transport":"carrier-pigeon"}}}`)
		wantLoadErr(t, dir, `unknown transport "carrier-pigeon"`)
	})
	t.Run("invalid name", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"my server":{"command":"x"}}}`)
		wantLoadErr(t, dir, `server name "my server" must match`)
	})
	t.Run("relative url", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"a":{"url":"/mcp"}}}`)
		wantLoadErr(t, dir, "absolute URL")
	})
	t.Run("too many servers", func(t *testing.T) {
		dir := writePack(t, validPackYAML, true)
		var b strings.Builder
		b.WriteString(`{"mcpServers":{`)
		for i := 0; i < maxMCPServers+1; i++ {
			b.WriteString(`"s`)
			b.WriteString(strings.Repeat("x", i)) // unique valid names
			b.WriteString(`":{"command":"x"}`)
			if i < maxMCPServers {
				b.WriteString(",")
			}
		}
		b.WriteString(`}}`)
		writeMCPJSON(t, dir, b.String())
		wantLoadErr(t, dir, "servers declared, maximum is")
	})
}

func TestValidateMCPCrossReferences(t *testing.T) {
	t.Run("undeclared mcpServer", func(t *testing.T) {
		dir := writePack(t, validPackYAML+`tools:
  - {name: repo_search, kind: mcp, mcpServer: repo-index, mcpTool: search}
`, true)
		expectProblems(t, dir, `mcpServer "repo-index" is not declared in mcp.json`)
	})
	t.Run("declared resolves", func(t *testing.T) {
		dir := writePack(t, validPackYAML+`tools:
  - {name: repo_search, kind: mcp, mcpServer: repo-index, mcpTool: search}
`, true)
		writeMCPJSON(t, dir, `{"mcpServers":{"repo-index":{"command":"x"}}}`)
		if err := ValidatePack(dir); err != nil {
			t.Fatalf("ValidatePack: %v", err)
		}
	})
	t.Run("in-memory pack with bad transport", func(t *testing.T) {
		p := loadPack(t, writePack(t, validPackYAML, true))
		p.MCPServers = map[string]MCPServerSpec{"a": {Name: "a", Transport: "pigeon"}}
		err := p.Validate()
		if err == nil || !strings.Contains(err.Error(), `unknown transport "pigeon"`) {
			t.Fatalf("Validate err = %v", err)
		}
	})
}
