// mcpjson.go — the sibling mcp.json loader (docs/design/01-pack-spec.md
// §MCP servers). Claude Code .mcp.json-compatible: a map of named server
// specs, either stdio ({command, args, env}) or remote ({url, headers,
// insecure}). The env map doubles as the HTTP header set for http/sse
// servers, so one spec shape serves both; a `headers` key is accepted as the
// explicit HTTP spelling and merged over `env`.
package pack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// MCP transports. Inference: command present ⇒ stdio, url present ⇒ http —
// an explicit `type`/`transport` key overrides ("sse" for legacy-SSE-only
// servers that answer the 2024-11-05 handshake).
const (
	MCPTransportStdio = "stdio"
	MCPTransportHTTP  = "http"
	MCPTransportSSE   = "sse"
)

// knownMCPTransports is the enum validated at load time.
var knownMCPTransports = []string{MCPTransportStdio, MCPTransportHTTP, MCPTransportSSE}

// maxMCPServers bounds one pack's server map (a pack referencing dozens of
// subprocess-spawning servers is almost certainly an authoring error).
const maxMCPServers = 64

// mcpServerNameRe constrains server names to tool-name-safe identifiers:
// each name is embedded into `mcp__<name>__<tool>`, which must stay a valid
// tool identifier (no spaces, dots, or path separators).
var mcpServerNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// MCPServerSpec is one mcp.json entry. Enabled defaults to true; a disabled
// server stays declared (tool lists may still reference it) but the engine
// never connects.
type MCPServerSpec struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	// Env is transport-dual: for stdio it is extra environment variables for
	// the child process; for http/sse it is the HTTP header set (e.g.
	// {"Authorization": "Bearer …"}). The mcp.json `headers` key merges over
	// it — `headers` is the explicit HTTP spelling.
	Env      map[string]string `json:"env,omitempty"`
	URL      string            `json:"url,omitempty"`
	Insecure bool              `json:"insecure,omitempty"` // skip TLS verification (self-signed endpoints)
	Enabled  bool              `json:"enabled"`
	// Roles scopes the server to a role subset (empty/absent = all roles).
	// Populated by the user-level MCP registry (<DataDir>/mcp_servers.json);
	// pack-level mcp.json rows may also carry it (additive, parsed below).
	// The pool/assembly reads it through roleMatches.
	Roles []string `json:"roles,omitempty"`
}

// mcpJSONServer is one raw mcp.json row before defaults/inference.
type mcpJSONServer struct {
	Type      string            `json:"type,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   *string           `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	URL       string            `json:"url,omitempty"`
	Insecure  bool              `json:"insecure,omitempty"`
	Roles     []string          `json:"roles,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
}

// mcpJSONFile is the raw mcp.json envelope.
type mcpJSONFile struct {
	MCPServers map[string]mcpJSONServer `json:"mcpServers"`
}

// loadMCPServers reads dir/mcp.json. Absent file ⇒ empty map (back-compat
// with packs that predate MCP); present-but-malformed ⇒ a load error naming
// the problem — an invalid server row is not silently dropped, because a
// role referencing it would only fail later, at connect time.
func loadMCPServers(dir string) (map[string]MCPServerSpec, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]MCPServerSpec{}, nil
		}
		return nil, fmt.Errorf("pack: reading mcp.json: %w", err)
	}
	if err := checkDuplicateJSONKeys(raw); err != nil {
		return nil, fmt.Errorf("pack: mcp.json: %w", err)
	}
	var file mcpJSONFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("pack: parsing mcp.json: %w", err)
	}
	out := make(map[string]MCPServerSpec, len(file.MCPServers))
	for name, row := range file.MCPServers {
		if !mcpServerNameRe.MatchString(name) {
			return nil, fmt.Errorf("pack: mcp.json: server name %q must match ^[A-Za-z][A-Za-z0-9_-]*$ (names become mcp__<name>__<tool>)", name)
		}
		spec := MCPServerSpec{
			Name:     name,
			Enabled:  row.Enabled == nil || *row.Enabled,
			Insecure: row.Insecure,
			URL:      row.URL,
			Args:     row.Args,
			Roles:    row.Roles,
		}
		if row.Command != nil {
			spec.Command = strings.TrimSpace(*row.Command)
		}
		// env doubles as headers; the explicit headers key wins on conflict.
		spec.Env = make(map[string]string, len(row.Env)+len(row.Headers))
		for k, v := range row.Env {
			spec.Env[k] = v
		}
		for k, v := range row.Headers {
			spec.Env[k] = v
		}
		switch {
		case row.Type != "":
			spec.Transport = row.Type
		case row.Transport != "":
			spec.Transport = row.Transport
		case spec.Command != "":
			spec.Transport = MCPTransportStdio
		case spec.URL != "":
			spec.Transport = MCPTransportHTTP
		}
		if spec.Transport == "" {
			return nil, fmt.Errorf("pack: mcp.json: server %q: needs command (stdio) or url (http/sse)", name)
		}
		if !contains(knownMCPTransports, spec.Transport) {
			return nil, fmt.Errorf("pack: mcp.json: server %q: unknown transport %q (want %s)",
				name, spec.Transport, strings.Join(knownMCPTransports, "|"))
		}
		switch spec.Transport {
		case MCPTransportStdio:
			if spec.Command == "" {
				return nil, fmt.Errorf("pack: mcp.json: server %q: transport stdio requires command", name)
			}
			if spec.URL != "" {
				return nil, fmt.Errorf("pack: mcp.json: server %q: command and url are mutually exclusive", name)
			}
		case MCPTransportHTTP, MCPTransportSSE:
			if spec.URL == "" {
				return nil, fmt.Errorf("pack: mcp.json: server %q: transport %s requires url", name, spec.Transport)
			}
			if spec.Command != "" {
				return nil, fmt.Errorf("pack: mcp.json: server %q: command and url are mutually exclusive", name)
			}
			u, err := parseAbsURL(spec.URL)
			if err != nil {
				return nil, fmt.Errorf("pack: mcp.json: server %q: bad url: %v", name, err)
			}
			spec.URL = u
		}
		out[name] = spec
	}
	if len(out) > maxMCPServers {
		return nil, fmt.Errorf("pack: mcp.json: %d servers declared, maximum is %d", len(out), maxMCPServers)
	}
	return out, nil
}

// checkDuplicateJSONKeys walks the raw JSON and rejects duplicate object keys
// (encoding/json's map decode silently keeps the last one — for server names
// that would silently mask a server).
func checkDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	type frame struct {
		first string // the object's first key labels it in the error path
		keys  map[string]bool
	}
	var stack []frame
	path := func() string {
		parts := make([]string, 0, len(stack))
		for _, f := range stack {
			if f.first != "" {
				parts = append(parts, f.first)
			}
		}
		return strings.Join(parts, ".")
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			// Malformed JSON is reported by the Unmarshal below; duplicate
			// detection only applies to well-formed files.
			return nil
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, frame{keys: map[string]bool{}})
			case '}':
				stack = stack[:len(stack)-1]
			}
		case string:
			if len(stack) == 0 {
				continue
			}
			top := &stack[len(stack)-1]
			if top.first == "" {
				top.first = t
			}
			if top.keys[t] {
				return fmt.Errorf("duplicate key %q in mcpServers.%s (json silently keeps the last value — fix the file)", t, path())
			}
			top.keys[t] = true
		}
	}
}

// parseAbsURL validates a remote server url: absolute http(s), no surrounding
// space tricks. Returns the normalized URL string.
func parseAbsURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if !u.IsAbs() {
		return "", fmt.Errorf("must be an absolute URL (got %q)", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("scheme must be http or https (got %q)", u.Scheme)
	}
	return u.String(), nil
}
