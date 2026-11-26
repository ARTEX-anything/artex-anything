package server

// llm_test.go: GET/PUT /api/llm regressions — the C2 page contract shape
// {"model","base_url"}, persistence to <DataDir>/config.json (unknown
// config fields preserved), and PUT validation.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestLLMGetPutRoundTrip(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	// GET reflects the Deps the server booted with.
	res := f.do("GET", "/api/llm", "")
	if res.Code != http.StatusOK {
		t.Fatalf("GET /api/llm: %d %s", res.Code, res.Body.String())
	}
	var got struct {
		Model   string `json:"model"`
		BaseURL string `json:"base_url"`
	}
	decodeInto(t, res, &got)
	if got.Model != "test-model" || got.BaseURL != "" {
		t.Errorf("GET = %+v, want model test-model, empty base_url", got)
	}

	// PUT persists and reflects; the file lands in DataDir.
	res = f.do("PUT", "/api/llm", `{"model":"new-model","base_url":"http://127.0.0.1:4000"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("PUT /api/llm: %d %s", res.Code, res.Body.String())
	}
	decodeInto(t, res, &got)
	if got.Model != "new-model" || got.BaseURL != "http://127.0.0.1:4000" {
		t.Errorf("PUT response = %+v, want the updated values", got)
	}
	res = f.do("GET", "/api/llm", "")
	decodeInto(t, res, &got)
	if got.Model != "new-model" || got.BaseURL != "http://127.0.0.1:4000" {
		t.Errorf("GET after PUT = %+v, want the updated values", got)
	}

	raw, err := os.ReadFile(filepath.Join(f.dataDir, "config.json"))
	if err != nil {
		t.Fatalf("config.json not written: %v", err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("config.json parse: %v (%s)", err, raw)
	}
	if file["model"] != "new-model" || file["base_url"] != "http://127.0.0.1:4000" {
		t.Errorf("config.json = %s, want the persisted model/base_url", raw)
	}
}

// An empty model is a 400 (PUT validates model non-empty).
func TestLLMPutRejectsEmptyModel(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	res := f.do("PUT", "/api/llm", `{"model":"  "}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("PUT empty model: %d %s, want 400", res.Code, res.Body.String())
	}
	// Nothing was persisted by the rejected PUT.
	if _, err := os.Stat(filepath.Join(f.dataDir, "config.json")); !os.IsNotExist(err) {
		t.Errorf("rejected PUT wrote config.json (stat err = %v)", err)
	}
}

// Unknown config fields survive a PUT (hand-edited configs must not lose
// keys the Config struct does not model).
func TestLLMPutPreservesUnknownFields(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	cfgPath := filepath.Join(f.dataDir, "config.json")
	handEdited := "{\n  \"model\": \"old\",\n  \"base_url\": \"\",\n  \"custom_tuning\": {\"a\": 1},\n  \"server_addr\": \":9999\"\n}\n"
	if err := os.WriteFile(cfgPath, []byte(handEdited), 0o644); err != nil {
		t.Fatal(err)
	}

	res := f.do("PUT", "/api/llm", `{"model":"m2","base_url":"u2"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", res.Code, res.Body.String())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file["custom_tuning"] == nil || file["server_addr"] != ":9999" {
		t.Errorf("config.json = %s, want custom_tuning and server_addr preserved", raw)
	}
	if file["model"] != "m2" || file["base_url"] != "u2" {
		t.Errorf("config.json = %s, want model m2 / base_url u2", raw)
	}
}

// An empty base_url clears the override (the provider default applies).
func TestLLMPutClearsBaseURL(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	if res := f.do("PUT", "/api/llm", `{"model":"m","base_url":"http://x"}`); res.Code != http.StatusOK {
		t.Fatalf("PUT 1: %d %s", res.Code, res.Body.String())
	}
	if res := f.do("PUT", "/api/llm", `{"model":"m"}`); res.Code != http.StatusOK {
		t.Fatalf("PUT 2: %d %s", res.Code, res.Body.String())
	}
	var got struct {
		BaseURL string `json:"base_url"`
	}
	decodeInto(t, f.do("GET", "/api/llm", ""), &got)
	if got.BaseURL != "" {
		t.Errorf("base_url = %q, want cleared", got.BaseURL)
	}
}
