// Command mcp-echo is the integration-test fixture: a minimal stdio MCP
// server (newline-delimited JSON-RPC 2.0, protocol 2024-11-05) that speaks
// initialize / tools/list / tools/call and whose single tool `ping` echoes
// its input back ("pong: <msg>").
//
// Test harness contract:
//   - ARTEX_MCP_ECHO_PIDFILE (env): the server writes its os.Getpid() there
//     at startup and REMOVES the file on graceful exit (stdin EOF). The
//     no-orphaned-children test asserts the file is gone after the engine
//     tears down the run's MCP pool.
//   - ARTEX_MCP_ECHO_GREETING (env): proves the mcp.json env map reaches
//     stdio children (the ping reply embeds it).
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	pidFile := os.Getenv("ARTEX_MCP_ECHO_PIDFILE")
	if pidFile != "" {
		if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", os.Getpid())), 0o644); err != nil {
			os.Exit(3)
		}
	}
	defer func() {
		if pidFile != "" {
			_ = os.Remove(pidFile)
		}
	}()

	greeting := os.Getenv("ARTEX_MCP_ECHO_GREETING")

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req request
		if err := json.Unmarshal(in.Bytes(), &req); err != nil || req.ID == 0 {
			continue // notification or noise: no reply
		}
		res := handle(&req, greeting)
		if err := out.Encode(res); err != nil {
			return
		}
	}
	// stdin EOF: graceful exit (the deferred remove runs — no orphan).
}

func handle(req *request, greeting string) *response {
	switch req.Method {
	case "initialize":
		raw, _ := json.Marshal(map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "echo", "version": "0.1.0"},
		})
		return ok(req, raw)
	case "tools/list":
		raw, _ := json.Marshal(map[string]any{
			"tools": []map[string]any{{
				"name":        "ping",
				"description": "echoes its input back",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"msg": map[string]any{"type": "string"}},
					"required":   []any{"msg"},
				},
			}},
		})
		return ok(req, raw)
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &params)
		if params.Name != "ping" {
			return fail(req, -32602, "unknown tool "+params.Name)
		}
		var args struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(params.Arguments, &args)
		text := "pong: " + args.Msg
		if greeting != "" {
			text += " [" + greeting + "]"
		}
		raw, _ := json.Marshal(map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": false,
		})
		return ok(req, raw)
	default:
		return fail(req, -32601, "method not found: "+req.Method)
	}
}

func ok(req *request, result json.RawMessage) *response {
	return &response{JSONRPC: "2.0", ID: req.ID, Result: result}
}

func fail(req *request, code int, msg string) *response {
	return &response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: msg}}
}
