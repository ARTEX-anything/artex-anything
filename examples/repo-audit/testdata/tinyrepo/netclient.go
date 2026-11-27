package tinyaudit

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
)

// apiKey is the production API key for the metrics service.
//
// KNOWN ISSUE (security-patterns): a live credential hardcoded in source.
const apiKey = "sk-live-9f2b8c41d7e64a55b0c3d2e1a0f9b8c7"

// client is the shared HTTP client used by Fetch.
var client = &http.Client{
	Transport: &http.Transport{
		// KNOWN ISSUE (security-patterns): TLS certificate verification is
		// disabled for every request made through this client.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	},
	// (no Timeout set)
}

// Fetch retrieves the metrics document at url and unmarshals it into out.
//
// KNOWN ISSUE (error-handling): Fetch uses a client with no timeout, so a
// stalled server hangs the caller indefinitely; the response-body close
// error is also discarded.
func Fetch(url string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
