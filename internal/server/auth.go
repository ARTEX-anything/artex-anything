// auth.go: first-run setup password + JWT session auth.
//
// First run: POST /api/auth/init {password} writes auth.json under the data
// directory — a bcrypt password hash plus a random JWT signing secret — and
// refuses (409) once the file exists. Login verifies the password against
// the hash and mints an HMAC-SHA256 JWT (24h expiry) returned in the body;
// clients set it as the artex_token cookie (Authorization: Bearer and a
// short-lived ?token= query fallback also work — ?token= exists for the SSE
// EventSource, which cannot set headers, and is deprecated in the logs).
package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// tokenTTL is the JWT validity window.
const tokenTTL = 24 * time.Hour

// cookieName is the auth cookie.
const cookieName = "artex_token"

// minPasswordLength guards the first-run setup against an accidental
// one-character password.
const minPasswordLength = 8

// authFile is the persisted auth state (AuthPath equivalent: <DataDir>/auth.json).
type authFile struct {
	PasswordHash string    `json:"password_hash"` // bcrypt
	JWTSecret    string    `json:"jwt_secret"`    // 32 random bytes, base64
	CreatedAt    time.Time `json:"created_at"`
}

// authStore is the in-memory auth state, loaded from/saved to auth.json.
type authStore struct {
	mu    sync.Mutex
	path  string
	state *authFile
}

// authPath is where auth state lives under a data directory.
func authPath(dataDir string) string { return filepath.Join(dataDir, "auth.json") }

// loadAuth reads auth.json (missing file = uninitialized server).
func loadAuth(dataDir string) *authStore {
	a := &authStore{path: authPath(dataDir)}
	raw, err := os.ReadFile(a.path)
	if err == nil {
		var f authFile
		if json.Unmarshal(raw, &f) == nil && f.JWTSecret != "" && f.PasswordHash != "" {
			a.state = &f
		}
	}
	return a
}

// initialized reports whether the setup password exists.
func (a *authStore) initialized() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state != nil
}

// init writes the first-run password hash + JWT secret. Second call → error.
func (a *authStore) init(password string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != nil {
		return errors.New("already initialized")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hashing password: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("generating JWT secret: %w", err)
	}
	f := &authFile{
		PasswordHash: string(hash),
		JWTSecret:    base64.StdEncoding.EncodeToString(key),
		CreatedAt:    time.Now().UTC(),
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.path, raw, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", a.path, err)
	}
	a.state = f
	return nil
}

// login verifies a password and returns a fresh JWT (24h).
func (a *authStore) login(password string) (token string, exp time.Time, err error) {
	a.mu.Lock()
	state := a.state
	a.mu.Unlock()
	if state == nil {
		return "", time.Time{}, errors.New("not initialized")
	}
	if bcrypt.CompareHashAndPassword([]byte(state.PasswordHash), []byte(password)) != nil {
		return "", time.Time{}, errBadCredentials
	}
	return a.sign(state, time.Now().Add(tokenTTL))
}

// changePassword verifies the current password, then rewrites the hash (the
// JWT secret is kept, so outstanding tokens survive a password change).
func (a *authStore) changePassword(current, next string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == nil {
		return errors.New("not initialized")
	}
	if bcrypt.CompareHashAndPassword([]byte(a.state.PasswordHash), []byte(current)) != nil {
		return errBadCredentials
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	f := *a.state
	f.PasswordHash = string(hash)
	raw, err := json.Marshal(&f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.path, raw, 0o600); err != nil {
		return err
	}
	a.state = &f
	return nil
}

var errBadCredentials = errors.New("bad credentials")

// --- JWT (HMAC-SHA256, minimal: header/claims/payload, exp enforced) --------

// sign mints a token with the given expiry.
func (a *authStore) sign(state *authFile, exp time.Time) (string, time.Time, error) {
	key, err := base64.StdEncoding.DecodeString(state.JWTSecret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("decoding JWT secret: %w", err)
	}
	header := base64url([]byte(`{"alg":"HS256","typ":"JWT"}`))
	claims := map[string]any{"exp": exp.Unix(), "iat": time.Now().Unix()}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	payload := base64url(cb)
	sig := hmacSHA256(key, header+"."+payload)
	return header + "." + payload + "." + base64url(sig), exp, nil
}

// verify checks signature and expiry.
func (a *authStore) verify(token string) bool {
	a.mu.Lock()
	state := a.state
	a.mu.Unlock()
	if state == nil {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(state.JWTSecret)
	if err != nil {
		return false
	}
	parts := splitToken(token)
	if len(parts) != 3 {
		return false
	}
	headerB64, payloadB64, sigB64 := parts[0], parts[1], parts[2]
	want := hmacSHA256(key, headerB64+"."+payloadB64)
	got, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || subtle.ConstantTimeCompare(want, got) != 1 {
		return false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(mustB64(payloadB64), &claims); err != nil {
		return false
	}
	return claims.Exp > time.Now().Unix()
}

// splitToken splits "h.p.s" without allocations beyond need.
func splitToken(t string) []string {
	var out []string
	start := 0
	for i := 0; i < len(t); i++ {
		if t[i] == '.' {
			out = append(out, t[start:i])
			start = i + 1
		}
	}
	out = append(out, t[start:])
	return out
}

func base64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func mustB64(s string) []byte {
	b, _ := base64.RawURLEncoding.DecodeString(s)
	return b
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// --- middleware --------------------------------------------------------------

// resolveToken extracts the bearer token: artex_token cookie first, then
// Authorization: Bearer, then the ?token= query (SSE fallback — accepted
// everywhere but logged as deprecated).
func (s *Server) resolveToken(r *http.Request) string {
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		return c.Value
	}
	const prefix = "Bearer "
	if h := r.Header.Get("Authorization"); len(h) > len(prefix) && h[:len(prefix)] == prefix {
		return h[len(prefix):]
	}
	if t := r.URL.Query().Get("token"); t != "" {
		s.logf("deprecated ?token= query auth used for %s (set the %s cookie instead)", r.URL.Path, cookieName)
		return t
	}
	return ""
}

// requireAuth guards a handler: a valid token must resolve from the cookie,
// the Authorization header, or (deprecated) the query.
func (s *Server) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := s.resolveToken(r)
		if tok == "" || !s.auth.verify(tok) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		h(w, r)
	}
}

// --- handlers -----------------------------------------------------------------

func (s *Server) handleAuthInit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.Password) < minPasswordLength {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("password must be at least %d characters", minPasswordLength))
		return
	}
	if s.auth.initialized() {
		writeErr(w, http.StatusConflict, "already initialized; log in instead")
		return
	}
	if err := s.auth.init(body.Password); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	token, exp, err := s.auth.login(body.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.logf("setup password initialized")
	writeJSON(w, http.StatusOK, map[string]any{"initialized": true, "token": token, "expires_at": exp.UTC()})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	token, exp, err := s.auth.login(body.Password)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "bad password")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "expires_at": exp.UTC()})
}

func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.New) < minPasswordLength {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("new password must be at least %d characters", minPasswordLength))
		return
	}
	if err := s.auth.changePassword(body.Current, body.New); err != nil {
		if errors.Is(err, errBadCredentials) {
			writeErr(w, http.StatusForbidden, "current password is wrong")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"initialized": s.auth.initialized()})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}
