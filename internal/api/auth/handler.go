// Package auth provides the authentication HTTP handlers and middleware.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
)

const sessionCookieName = "tinylab_session"
const sessionMaxAge = 24 * time.Hour

// maxSessions caps the number of live sessions held in memory. Tokens are
// only created by admin login / password setup / password change, so a store
// at capacity means repeated logins whose tokens never expired naturally;
// beyond the cap the oldest session is evicted.
const maxSessions = 1000

// sessionEntry is one live session: creation time, the session-bound CSRF
// token (returned to the UI after login and required on every state-changing
// management request), and the login owner (client address) for auditability.
type sessionEntry struct {
	createdAt time.Time
	csrf      string
	owner     string
}

// SessionStoreType is the thread-safe session token store.
type SessionStoreType struct {
	sync.RWMutex
	tokens map[string]sessionEntry
}

// ClearAll removes all sessions from the store.
func (s *SessionStoreType) ClearAll() {
	s.Lock()
	defer s.Unlock()
	s.tokens = make(map[string]sessionEntry)
}

// StoreToken stores a token with the current timestamp and a fresh
// session-bound CSRF token.
func (s *SessionStoreType) StoreToken(token string) {
	s.Lock()
	defer s.Unlock()
	s.tokens[token] = sessionEntry{createdAt: time.Now(), csrf: randomToken(), owner: ""}
	s.sweepLocked()
}

// NewSession creates a session token and its bound CSRF token in one step and
// records the login owner.
func (s *SessionStoreType) NewSession(owner string) (token, csrf string, err error) {
	token, err = GenerateToken()
	if err != nil {
		return "", "", err
	}
	csrf = randomToken()
	s.Lock()
	s.tokens[token] = sessionEntry{createdAt: time.Now(), csrf: csrf, owner: owner}
	s.sweepLocked()
	s.Unlock()
	return token, csrf, nil
}

// sweepLocked evicts expired sessions and then the oldest remaining sessions
// beyond the capacity cap. The caller must hold the write lock.
func (s *SessionStoreType) sweepLocked() {
	if len(s.tokens) <= maxSessions {
		return
	}
	now := time.Now()
	for tok, e := range s.tokens {
		if now.Sub(e.createdAt) > sessionMaxAge {
			delete(s.tokens, tok)
		}
	}
	for len(s.tokens) > maxSessions {
		var oldest string
		var oldestAt time.Time
		for tok, e := range s.tokens {
			if oldest == "" || e.createdAt.Before(oldestAt) {
				oldest, oldestAt = tok, e.createdAt
			}
		}
		delete(s.tokens, oldest)
	}
}

// SessionStore is the global session token store.
var SessionStore = &SessionStoreType{tokens: make(map[string]sessionEntry)}

// GenerateToken returns a cryptographically random hex token.
func GenerateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// randomToken returns a cryptographically random hex token, or "" when the
// RNG fails (the session then simply carries no CSRF protection and every
// state-changing request is rejected, which is fail-closed).
func randomToken() string {
	t, err := GenerateToken()
	if err != nil {
		return ""
	}
	return t
}

// IsValidSession reports whether the given token has a valid (non-expired) session.
func IsValidSession(token string) bool {
	if token == "" {
		return false
	}
	SessionStore.RLock()
	entry, ok := SessionStore.tokens[token]
	SessionStore.RUnlock()
	if !ok {
		return false
	}
	if time.Since(entry.createdAt) > sessionMaxAge {
		SessionStore.Lock()
		delete(SessionStore.tokens, token)
		SessionStore.Unlock()
		return false
	}
	return true
}

// CSRFToken returns the CSRF token bound to the given session token, or ""
// when no such session exists.
func CSRFToken(sessionToken string) string {
	if sessionToken == "" {
		return ""
	}
	SessionStore.RLock()
	defer SessionStore.RUnlock()
	return SessionStore.tokens[sessionToken].csrf
}

// SetSessionCookie sets the session cookie on the response.
func SetSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   0,
	})
}

// Handler holds auth dependencies and provides handler methods.
type Handler struct {
	d *apibase.Deps
}

// NewHandler creates a new auth Handler.
func NewHandler(d *apibase.Deps) *Handler {
	return &Handler{d: d}
}

// Register registers auth routes and returns the auth middleware for use
// by other domains. The returned middleware enforces sessions and CSRF only
// when password protection is enabled.
func (h *Handler) Register(r chi.Router) func(http.Handler) http.Handler {
	loginLimiter := newLoginRateLimiter()

	// Auth status, login, and optional password setup remain public routes.
	r.Get("/auth/status", h.AuthStatusHandler)
	r.Post("/auth/login", loginLimiter.Wrap(h.LoginHandler))
	r.Post("/auth/setup", h.SetupHandler)

	// Protected: register the logout route inside a group with the combined
	// auth + CSRF middleware.
	r.Group(func(r chi.Router) {
		r.Use(h.AuthMiddleware)
		r.Post("/auth/logout", h.LogoutHandler)
	})

	return h.AuthMiddleware
}

func (h *Handler) isAuthEnabled() bool {
	cfg := h.d.Reg.Config()
	return cfg.Security.PasswordEnabled
}

// AuthMiddleware is the management API gate. When password protection is
// disabled, management routes remain directly accessible. When enabled, a
// valid session is required and state-changing requests additionally pass the
// CSRF/origin/content-type checks.
func (h *Handler) AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.isAuthEnabled() {
			next.ServeHTTP(w, r)
			return
		}

		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || !IsValidSession(cookie.Value) {
			apibase.WriteAPIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		if isStateChanging(r.Method) && !h.csrfChecksPass(w, r, cookie.Value) {
			return
		}

		next.ServeHTTP(w, r)
	})
}

// csrfChecksPass enforces the CSRF contract for state-changing requests:
// a session-bound X-CSRF-Token, a local Origin, and a JSON or multipart
// Content-Type. It writes the error response and returns false when any
// check fails.
func (h *Handler) csrfChecksPass(w http.ResponseWriter, r *http.Request, sessionToken string) bool {
	// 1. Session-bound CSRF token. A session whose RNG failed carries an
	// empty token and rejects everything (fail-closed).
	expected := CSRFToken(sessionToken)
	provided := r.Header.Get("X-CSRF-Token")
	if expected == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		apibase.WriteAPIError(w, http.StatusForbidden, "invalid or missing CSRF token")
		return false
	}
	// 2. Origin/Referer must be the local management origin when present.
	// Browsers always send Origin on cross-origin requests; a request with
	// neither header is a non-browser client, which is still bound by the
	// CSRF token check above.
	if !originAllowed(r, h.d.Reg.Config().Port) {
		apibase.WriteAPIError(w, http.StatusForbidden, "cross-origin request rejected")
		return false
	}
	// 3. JSON APIs must declare application/json; multipart uploads are
	// exempt from the content-type rule (their CSRF is the header check
	// above). An absent Content-Type is tolerated for bodyless requests and
	// plain non-browser clients; form-encoded and text/plain bodies are
	// rejected so simple HTML form submissions cannot reach the API.
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt := strings.TrimSpace(strings.SplitN(ct, ";", 2)[0])
		if mt != "application/json" && mt != "multipart/form-data" {
			apibase.WriteAPIError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json or multipart/form-data")
			return false
		}
	}
	return true
}

// isStateChanging reports whether the HTTP method can mutate state.
func isStateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// originAllowed reports whether the request's Origin (or Referer fallback)
// matches the local management origin: http(s)://127.0.0.1:<port>,
// http(s)://localhost:<port>, or http(s)://[::1]:<port>. A missing Origin
// and Referer passes (non-browser client); the CSRF token check still
// applies. Any other origin (external site, different localhost port) is
// rejected, which is the defense against same-site different-port CSRF.
func originAllowed(r *http.Request, port int) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return false
	}
	if p := u.Port(); p != "" {
		return p == strconv.Itoa(port)
	}
	return port == 80
}

// AuthStatusHandler returns the current auth status. Disabled password
// protection is an intentional open-management mode, so it is reported as
// authenticated and never as setup-required.
func (h *Handler) AuthStatusHandler(w http.ResponseWriter, r *http.Request) {
	enabled := h.isAuthEnabled()
	loggedIn := !enabled
	csrf := ""
	if enabled {
		if cookie, err := r.Cookie(sessionCookieName); err == nil {
			loggedIn = IsValidSession(cookie.Value)
			if loggedIn {
				csrf = CSRFToken(cookie.Value)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"authEnabled":     enabled,
		"passwordEnabled": enabled,
		"setupRequired":   false,
		"loggedIn":        loggedIn,
		"authenticated":   loggedIn,
		"csrfToken":       csrf,
	})
}

// requireJSONBody rejects requests that declare a non-JSON content type.
// Login and setup are JSON-only APIs; form-encoded submissions are refused
// (defense-in-depth against login CSRF via HTML forms).
func requireJSONBody(w http.ResponseWriter, r *http.Request) bool {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt := strings.TrimSpace(strings.SplitN(ct, ";", 2)[0])
		if mt != "application/json" {
			apibase.WriteAPIError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return false
		}
	}
	return true
}

// LoginHandler handles password-based login. Login is only meaningful when
// password protection is enabled; disabled protection is already open.
func (h *Handler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	if !requireJSONBody(w, r) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	cfg := h.d.Reg.Config()
	if !cfg.Security.PasswordEnabled {
		apibase.WriteAPIError(w, http.StatusUnauthorized, "password protection is disabled")
		return
	}
	// Defense-in-depth: password protection is enabled but no password was ever
	// saved. finalizeConfig normalizes this to disabled on load, but if we
	// somehow reach here, reject login instead of granting access.
	if cfg.Security.PasswordEncrypted == "" || cfg.Security.EncryptionKey == "" {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "password protection is enabled but no password is configured")
		return
	}
	plaintext, err := config.Decrypt(cfg.Security.EncryptionKey, cfg.Security.PasswordEncrypted)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to decrypt password")
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Password), []byte(plaintext)) != 1 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "wrong password"})
		return
	}
	// Success is recorded explicitly with the rate limiter — never inferred
	// from the response status code or an implicit 200 Write (F-26).
	if g, ok := loginGuardFrom(r.Context()); ok {
		g.Success()
	}
	token, csrf, err := SessionStore.NewSession(r.RemoteAddr)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to generate session")
		return
	}
	SetSessionCookie(w, token)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "csrfToken": csrf})
}

// SetupHandler optionally enables password protection from the open mode. It
// sets a password, persists the config, clears stale sessions, and mints the
// caller a fresh session + CSRF token. When protection is already enabled the
// endpoint rejects with 409.
func (h *Handler) SetupHandler(w http.ResponseWriter, r *http.Request) {
	if !requireJSONBody(w, r) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	cfg := h.d.Reg.Config()
	if cfg.Security.PasswordEnabled {
		apibase.WriteAPIError(w, http.StatusConflict, "password protection is already configured; use /api/auth/login")
		return
	}
	if req.Password == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "password is required")
		return
	}
	key, err := config.GenerateKey()
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to generate encryption key")
		return
	}
	encrypted, err := config.Encrypt(key, req.Password)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to encrypt password")
		return
	}
	cfg.Security.EncryptionKey = key
	cfg.Security.PasswordEncrypted = encrypted
	cfg.Security.PasswordEnabled = true
	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	SessionStore.ClearAll()
	token, csrf, err := SessionStore.NewSession(r.RemoteAddr)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to generate session")
		return
	}
	SetSessionCookie(w, token)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "csrfToken": csrf})
}

// ConfigurePassword 执行管理密码保护的 setup / change / disable 变更，复用
// AES-256-GCM 静态加密存储与全局 Session 清理逻辑。错误消息绝不回显任何密码。
// 当 action=="setup" 且当前 harness.token 为空时返回 warning 提示 fail-closed 行为。
func (h *Handler) ConfigurePassword(action, password, currentPassword string) (warning string, status int, err error) {
	action = strings.ToLower(strings.TrimSpace(action))
	cfg := h.d.Reg.Config()

	verifyCurrent := func() (int, error) {
		if currentPassword == "" {
			return 0, nil
		}
		if cfg.Security.PasswordEncrypted == "" || cfg.Security.EncryptionKey == "" {
			return http.StatusInternalServerError, errDecryptFailed("password protection is enabled but no password is configured")
		}
		plaintext, decErr := config.Decrypt(cfg.Security.EncryptionKey, cfg.Security.PasswordEncrypted)
		if decErr != nil {
			return http.StatusInternalServerError, errDecryptFailed("failed to decrypt current password")
		}
		if subtle.ConstantTimeCompare([]byte(currentPassword), []byte(plaintext)) != 1 {
			return http.StatusUnauthorized, errDecryptFailed("current password is incorrect")
		}
		return 0, nil
	}

	switch action {
	case "setup":
		if cfg.Security.PasswordEnabled {
			return "", http.StatusConflict, errDecryptFailed("password protection is already configured; use change")
		}
		if strings.TrimSpace(password) == "" {
			return "", http.StatusBadRequest, errDecryptFailed("password is required")
		}
		key, err := config.GenerateKey()
		if err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to generate encryption key")
		}
		encrypted, err := config.Encrypt(key, password)
		if err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to encrypt password")
		}
		cfg.Security.EncryptionKey = key
		cfg.Security.PasswordEncrypted = encrypted
		cfg.Security.PasswordEnabled = true
		if err := h.d.SaveConfigAndReload(&cfg); err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to save config")
		}
		SessionStore.ClearAll()
		if cfg.Harness.Token == "" {
			warning = "harness.token is empty; subsequent Harness requests will fail-closed until a token is configured"
		}
		return warning, http.StatusOK, nil

	case "change":
		if !cfg.Security.PasswordEnabled {
			return "", http.StatusConflict, errDecryptFailed("password protection is disabled; use setup")
		}
		if strings.TrimSpace(password) == "" {
			return "", http.StatusBadRequest, errDecryptFailed("password is required")
		}
		if st, vErr := verifyCurrent(); vErr != nil {
			return "", st, vErr
		}
		key, err := config.GenerateKey()
		if err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to generate encryption key")
		}
		encrypted, err := config.Encrypt(key, password)
		if err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to encrypt password")
		}
		cfg.Security.EncryptionKey = key
		cfg.Security.PasswordEncrypted = encrypted
		cfg.Security.PasswordEnabled = true
		if err := h.d.SaveConfigAndReload(&cfg); err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to save config")
		}
		SessionStore.ClearAll()
		return "", http.StatusOK, nil

	case "disable":
		if !cfg.Security.PasswordEnabled {
			SessionStore.ClearAll()
			return "", http.StatusOK, nil
		}
		if st, vErr := verifyCurrent(); vErr != nil {
			return "", st, vErr
		}
		cfg.Security.PasswordEnabled = false
		cfg.Security.PasswordEncrypted = ""
		cfg.Security.EncryptionKey = ""
		if err := h.d.SaveConfigAndReload(&cfg); err != nil {
			return "", http.StatusInternalServerError, errDecryptFailed("failed to save config")
		}
		SessionStore.ClearAll()
		return "", http.StatusOK, nil

	default:
		return "", http.StatusBadRequest, errDecryptFailed("invalid action (must be setup, change, or disable)")
	}
}

type authMsgError string

func (e authMsgError) Error() string { return string(e) }

func errDecryptFailed(msg string) error { return authMsgError(msg) }

// LogoutHandler clears the session cookie.
func (h *Handler) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(sessionCookieName)
	if err == nil {
		SessionStore.Lock()
		delete(SessionStore.tokens, cookie.Value)
		SessionStore.Unlock()
	}
	SetSessionCookie(w, "")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
