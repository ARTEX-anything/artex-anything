// mcpuser.go — the user-level MCP server registry and ${VAR} interpolation.
//
// The registry file <DataDir>/mcp_servers.json holds servers that apply
// across ALL packs (pack mcp.json scopes to one bundle). Shape mirrors
// pack/mcp.json's envelope, plus one extra per-server field:
//
//	{"mcpServers": {"<name>": {"url"/"command…", "env"/"headers", "roles"?}}}
//
// Secrets never live in the file: values are ${VAR} TEMPLATES expanded from
// the serve process environment at CONNECT time (engine/loop's MCP pool and
// the manager chat pool) — never at load time, never at save time, never at
// registry-API read time. The on-disk file therefore always contains the
// raw template; the CRUD API returns templates verbatim.
//
// Validation reuses pack/mcpjson.go's rules (same name regex, transport
// inference and enum, command-xor-url, env/headers merge, duplicate-key
// rejection, 64-server cap) — the two loaders stay intentionally parallel
// because pack cannot export its loader without widening its API surface.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/artex-anything/artex-anything/pack"
)

// mcpServersFile is the registry file name under the data directory.
const mcpServersFile = "mcp_servers.json"

// MCPServersPath is the user-level MCP registry location:
// <DataDir>/mcp_servers.json.
func (c *Config) MCPServersPath() string { return filepath.Join(c.DataDir, mcpServersFile) }

// --- ${VAR} interpolation --------------------------------------------------------

// envRefRe matches ONLY the ${VAR} form (deterministic: bare $VAR is left
// alone — a URL containing `$1` or a Windows-style `$var` must never
// silently expand). Names are POSIX-ish identifiers.
var envRefRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnvRefs expands every ${VAR} reference in s through lookup. An
// unset/unknown variable is left verbatim — callers that must fail on an
// unset variable check EnvRefs first (see loop's connect path, which turns
// a miss into a named error). lookup may be nil (os.LookupEnv).
func ExpandEnvRefs(s string, lookup func(string) (string, bool)) string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return envRefRe.ReplaceAllStringFunc(s, func(ref string) string {
		name := ref[2 : len(ref)-1]
		if v, ok := lookup(name); ok {
			return v
		}
		return ref
	})
}

// EnvRefs lists the ${VAR} names referenced by s, first appearance first,
// duplicates collapsed. Used by callers that validate references before (or
// instead of) expanding them.
func EnvRefs(s string) []string {
	matches := envRefRe.FindAllStringSubmatch(s, -1)
	out := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, m := range matches {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// ExpandEnvMap expands every VALUE of an env/headers map (keys stay raw —
// header names are not templates).
func ExpandEnvMap(m map[string]string, lookup func(string) (string, bool)) map[string]string {
	if len(m) == 0 {
		return m
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = ExpandEnvRefs(v, lookup)
	}
	return out
}

// ExpandMCPServerSpec expands ${VAR} references in one server spec against
// the process environment: the url, the command, every args element, and
// every env/headers VALUE (keys stay raw — header names are not templates).
// Only the `${VAR}` form expands (bare $VAR never does — deterministic, and
// URLs containing `$1`-style text must pass through untouched). An unset
// variable is a named error — `environment variable X not set (referenced
// in mcp server "name" url)` — so the operator knows exactly which variable
// to export. This is the CONNECT-time expansion (engine/loop's MCP pool,
// the manager chat pool, the server's refresh/health probes): spec files
// and registry responses always carry the raw templates.
func ExpandMCPServerSpec(spec pack.MCPServerSpec) (pack.MCPServerSpec, error) {
	lookup := os.LookupEnv
	expand := func(field, value string) (string, error) {
		for _, name := range EnvRefs(value) {
			if _, ok := lookup(name); !ok {
				return "", fmt.Errorf("environment variable %s not set (referenced in mcp server %q %s)", name, spec.Name, field)
			}
		}
		return ExpandEnvRefs(value, lookup), nil
	}
	out := spec
	if spec.URL != "" {
		v, err := expand("url", spec.URL)
		if err != nil {
			return out, err
		}
		out.URL = v
	}
	if spec.Command != "" {
		v, err := expand("command", spec.Command)
		if err != nil {
			return out, err
		}
		out.Command = v
	}
	if len(spec.Args) > 0 {
		args := make([]string, len(spec.Args))
		for i, a := range spec.Args {
			v, err := expand("args", a)
			if err != nil {
				return out, err
			}
			args[i] = v
		}
		out.Args = args
	}
	if len(spec.Env) > 0 {
		env := make(map[string]string, len(spec.Env))
		for k, v := range spec.Env {
			ev, err := expand("env "+k, v)
			if err != nil {
				return out, err
			}
			env[k] = ev
		}
		out.Env = env
	}
	return out, nil
}

// --- registry file ---------------------------------------------------------------

// userMCPFile is the raw registry envelope.
type userMCPFile struct {
	MCPServers map[string]userMCPServer `json:"mcpServers"`
}

// userMCPServer is one raw registry row before defaults/inference (the
// pack/mcp.json row shape plus `roles`).
type userMCPServer struct {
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

// LoadUserMCPServers reads the registry at path. Absent file ⇒ an empty map
// (no user servers configured); present-but-malformed ⇒ an error naming the
// problem — a broken row is never silently dropped (a role would only fail
// later, at connect time).
func LoadUserMCPServers(path string) (map[string]pack.MCPServerSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]pack.MCPServerSpec{}, nil
		}
		return nil, fmt.Errorf("config: reading %s: %w", path, err)
	}
	if err := checkDuplicateJSONKeys(raw); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	var file userMCPFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("config: parsing %s: %w", path, err)
	}
	out := make(map[string]pack.MCPServerSpec, len(file.MCPServers))
	for name, row := range file.MCPServers {
		spec, err := userMCPSpec(name, row)
		if err != nil {
			return nil, fmt.Errorf("config: %s: %w", path, err)
		}
		out[name] = spec
	}
	if len(out) > maxUserMCPServers {
		return nil, fmt.Errorf("config: %s: %d servers declared, maximum is %d", path, len(out), maxUserMCPServers)
	}
	return out, nil
}

// maxUserMCPServers bounds the registry (same rationale as pack's cap).
const maxUserMCPServers = 64

// userMCPServerNameRe is the registry's server-name rule: like pack's, but
// dots allowed — Claude-Code-style names ("z.ai-web-search-sse") are the
// documented motivating case. Dots never reach a session tool name: the
// engine sanitizes them to '_' when deriving mcp__<server>__<tool>.
var userMCPServerNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)

// knownUserMCPTransports is the validated enum.
var knownUserMCPTransports = []string{pack.MCPTransportStdio, pack.MCPTransportHTTP, pack.MCPTransportSSE}

// userMCPSpec applies the mcp.json row semantics to one registry row.
func userMCPSpec(name string, row userMCPServer) (pack.MCPServerSpec, error) {
	if !userMCPServerNameRe.MatchString(name) {
		return pack.MCPServerSpec{}, fmt.Errorf(`server name %q must match ^[A-Za-z][A-Za-z0-9_.-]*$ (letters, digits, dots, dashes, underscores; names become mcp__<name>__<tool> with dots sanitized)`, name)
	}
	spec := pack.MCPServerSpec{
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
	// env doubles as headers; the explicit headers key wins on conflict
	// (pack/mcpjson.go semantics).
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
		spec.Transport = pack.MCPTransportStdio
	case spec.URL != "":
		spec.Transport = pack.MCPTransportHTTP
	}
	if spec.Transport == "" {
		return pack.MCPServerSpec{}, fmt.Errorf("server %q: needs command (stdio) or url (http/sse)", name)
	}
	if !containsUser(knownUserMCPTransports, spec.Transport) {
		return pack.MCPServerSpec{}, fmt.Errorf("server %q: unknown transport %q (want %s)", name, spec.Transport, strings.Join(knownUserMCPTransports, "|"))
	}
	switch spec.Transport {
	case pack.MCPTransportStdio:
		if spec.Command == "" {
			return pack.MCPServerSpec{}, fmt.Errorf("server %q: transport stdio requires command", name)
		}
		if spec.URL != "" {
			return pack.MCPServerSpec{}, fmt.Errorf("server %q: command and url are mutually exclusive", name)
		}
	case pack.MCPTransportHTTP, pack.MCPTransportSSE:
		if spec.URL == "" {
			return pack.MCPServerSpec{}, fmt.Errorf("server %q: transport %s requires url", name, spec.Transport)
		}
		if spec.Command != "" {
			return pack.MCPServerSpec{}, fmt.Errorf("server %q: command and url are mutually exclusive", name)
		}
		u, err := userParseAbsURL(spec.URL)
		if err != nil {
			return pack.MCPServerSpec{}, fmt.Errorf("server %q: bad url: %v", name, err)
		}
		spec.URL = u
	}
	return spec, nil
}

// ValidateUserMCPServer validates one server spec against the same rules the
// loader applies (name regex, transport enum/inference, command-xor-url,
// absolute http(s) url). Used by the CRUD API before a PUT persists.
func ValidateUserMCPServer(name string, spec pack.MCPServerSpec) error {
	row := userMCPServer{
		Type:      spec.Transport,
		Command:   &spec.Command,
		Args:      spec.Args,
		Env:       spec.Env,
		URL:       spec.URL,
		Insecure:  spec.Insecure,
		Roles:     spec.Roles,
		Enabled:   &spec.Enabled,
		Transport: spec.Transport,
	}
	if spec.Command == "" {
		row.Command = nil
	}
	_, err := userMCPSpec(name, row)
	return err
}

// UpsertUserMCPServer inserts or replaces one registry entry and persists
// the whole file atomically (write-temp-rename). The spec is stored as
// given — ${VAR} templates pass through untouched; expansion happens only
// at connect time.
func UpsertUserMCPServer(path string, name string, spec pack.MCPServerSpec) error {
	if !userMCPServerNameRe.MatchString(name) {
		return fmt.Errorf("config: server name %q must match ^[A-Za-z][A-Za-z0-9_.-]*$", name)
	}
	if err := ValidateUserMCPServer(name, spec); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	servers, err := LoadUserMCPServers(path)
	if err != nil {
		return err
	}
	spec.Name = name
	servers[name] = spec
	return SaveUserMCPServers(path, servers)
}

// DeleteUserMCPServer removes one registry entry (unknown name ⇒ an error)
// and persists the file atomically.
func DeleteUserMCPServer(path, name string) error {
	servers, err := LoadUserMCPServers(path)
	if err != nil {
		return err
	}
	if _, ok := servers[name]; !ok {
		return fmt.Errorf("config: no user MCP server named %q", name)
	}
	delete(servers, name)
	return SaveUserMCPServers(path, servers)
}

// SaveUserMCPServers persists the registry atomically: marshal, write a
// temp file in the same directory, fsync, rename over the target. A crash
// mid-write therefore never leaves a truncated registry, and concurrent
// readers see either the old or the new file — never a partial one.
func SaveUserMCPServers(path string, servers map[string]pack.MCPServerSpec) error {
	if len(servers) > maxUserMCPServers {
		return fmt.Errorf("config: %d servers declared, maximum is %d", len(servers), maxUserMCPServers)
	}
	file := userMCPFile{MCPServers: make(map[string]userMCPServer, len(servers))}
	for name, spec := range servers {
		if !userMCPServerNameRe.MatchString(name) {
			return fmt.Errorf("config: server name %q must match ^[A-Za-z][A-Za-z0-9_.-]*$", name)
		}
		if err := ValidateUserMCPServer(name, spec); err != nil {
			return fmt.Errorf("config: server %q: %w", name, err)
		}
		// One stored shape: transport is written explicitly (no reliance on
		// re-inference), env carries the merged env/headers set, roles as-is.
		file.MCPServers[name] = userMCPServer{
			Transport: spec.Transport,
			Command:   cmdPtr(spec.Command),
			Args:      spec.Args,
			Env:       spec.Env,
			URL:       spec.URL,
			Insecure:  spec.Insecure,
			Roles:     spec.Roles,
			Enabled:   boolPtr(spec.Enabled),
		}
	}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encoding %s: %w", path, err)
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("config: creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+mcpServersFile+".*.tmp")
	if err != nil {
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: writing %s: %w", path, err)
	}
	return nil
}

func cmdPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func boolPtr(b bool) *bool { return &b }

func containsUser(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// userParseAbsURL mirrors pack's parseAbsURL (absolute http/https only).
func userParseAbsURL(raw string) (string, error) {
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

// checkDuplicateJSONKeys is config's copy of pack/mcpjson.go's duplicate-key
// walk (encoding/json silently keeps the last duplicate — for server names
// that would silently mask a server). Error text names the registry file.
func checkDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	type frame struct {
		first string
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
			return nil // malformed JSON is reported by the Unmarshal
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
