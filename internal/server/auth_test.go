package server

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// init is first-run only: the second call is a 409.
func TestAuthInitOnlyOnce(t *testing.T) {
	f := newTestServer(t, fixtureOpts{}) // init happens in the fixture
	res := f.doRaw("POST", "/api/auth/init", `{"password":"another-password"}`, nil)
	if res.Code != http.StatusConflict {
		t.Errorf("second init: %d, want 409", res.Code)
	}
}

// Login: wrong password 401, correct password mints a working token.
func TestAuthLoginFlow(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	res := f.doRaw("POST", "/api/auth/login", `{"password":"wrong-password"}`, nil)
	if res.Code != http.StatusUnauthorized {
		t.Errorf("wrong password: %d, want 401", res.Code)
	}

	res = f.doRaw("POST", "/api/auth/login", `{"password":"test-password-1"}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("login: %d %s", res.Code, res.Body.String())
	}

	// The token authorizes /api/auth/me via cookie, bearer, and (deprecated)
	// query — each in turn.
	var out struct {
		Token string `json:"token"`
	}
	decodeInto(t, res, &out)
	if out.Token == "" {
		t.Fatal("no token minted")
	}
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"cookie", map[string]string{"Cookie": cookieName + "=" + out.Token}},
		{"bearer", map[string]string{"Authorization": "Bearer " + out.Token}},
		{"query", nil}, // handled below (token in the URL)
	} {
		path := "/api/auth/me"
		if tc.name == "query" {
			path = "/api/auth/me?token=" + out.Token
		}
		res := f.doRaw("GET", path, "", tc.headers)
		if res.Code != http.StatusOK {
			t.Errorf("%s auth: %d %s", tc.name, res.Code, res.Body.String())
		}
	}
}

// Garbage and expired tokens are 401.
func TestAuthBadTokens(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	for name, tok := range map[string]string{
		"garbage":     "not-a-jwt",
		"wrong-sig":   "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJleHAiOjk5OTk5OTk5OTl9.AB",
		"empty-claim": "",
	} {
		res := f.doRaw("GET", "/api/auth/me", "", map[string]string{
			"Authorization": "Bearer " + tok,
		})
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s token: %d, want 401", name, res.Code)
		}
	}

	// A correctly signed but expired token.
	token, _, err := f.srv.auth.sign(f.srv.auth.state, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	res := f.doRaw("GET", "/api/auth/me", "", map[string]string{
		"Authorization": "Bearer " + token,
	})
	if res.Code != http.StatusUnauthorized {
		t.Errorf("expired token: %d, want 401", res.Code)
	}
}

// Unauthenticated protected routes are 401 JSON.
func TestAuthRequired(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	for _, path := range []string{
		"/api/tasks", "/api/usage", "/api/approvals/pending", "/api/packs",
	} {
		res := f.doRaw("GET", path, "", nil)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s unauthenticated: %d, want 401", path, res.Code)
		}
	}
	// /api/auth/state stays public.
	res := f.doRaw("GET", "/api/auth/state", "", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "initialized") {
		t.Errorf("auth state: %d %q", res.Code, res.Body.String())
	}
}

// Password change: wrong current 403, correct rewrites the hash and the new
// password logs in.
func TestAuthPasswordChange(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	res := f.do("POST", "/api/auth/password", `{"current":"nope-wrong","new":"new-password-9"}`)
	if res.Code != http.StatusForbidden {
		t.Errorf("wrong current: %d, want 403", res.Code)
	}

	res = f.do("POST", "/api/auth/password", `{"current":"test-password-1","new":"new-password-9"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("change: %d %s", res.Code, res.Body.String())
	}

	res = f.doRaw("POST", "/api/auth/login", `{"password":"new-password-9"}`, nil)
	if res.Code != http.StatusOK {
		t.Errorf("login with new password: %d %s", res.Code, res.Body.String())
	}
	res = f.doRaw("POST", "/api/auth/login", `{"password":"test-password-1"}`, nil)
	if res.Code != http.StatusUnauthorized {
		t.Errorf("old password still valid: %d, want 401", res.Code)
	}
}

// Short passwords are rejected at init and change time.
func TestAuthPasswordPolicy(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	res := f.do("POST", "/api/auth/password", `{"current":"test-password-1","new":"short"}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("short new password: %d, want 400", res.Code)
	}
}
