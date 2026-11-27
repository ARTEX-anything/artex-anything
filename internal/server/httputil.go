// httputil.go: small shared helpers for the server handlers (JSON encode,
// path-id parsing, body decode).
package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

// jsonEncode writes v as JSON (writeJSON's engine; separated so the helper
// file owns the encoder import).
func jsonEncode(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}

// pathID parses a decimal id path/query value; ok=false on garbage.
func pathID(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// atoiDefault parses s or returns def when empty/garbage.
func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// parseI64 parses a decimal int64 (SSE Last-Event-ID).
func parseI64(s string) (int64, error) {
	return strconv.ParseInt(s, 10, 64)
}

// formatID renders a task id as its map key.
func formatID(id int64) string { return strconv.FormatInt(id, 10) }

// decodeBody decodes the request's JSON body into dst (max 1 MiB).
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeBodyE(r, dst); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// decodeBodyE is decodeBody's error-carrying form (callers that distinguish
// http.MaxBytesError for a 413).
func decodeBodyE(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(dst)
}
