// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	Version = "4.3.0-go.snapshot"
	label   = "Go · read-only snapshot"
	maxBody = 8192
)

// The sole principal is the operator of a separate snapshot, not a principal
// on a Python installation. Existing administrator, account and API tokens
// must never be imported here or delegated to a backing service.
type gate struct {
	registry
	tokenFile string
	next      http.Handler
	now       func() time.Time
}

// New requires a usable private credential before a socket can be opened.
func New(tokenFile string, next http.Handler) (http.Handler, error) {
	if _, err := readToken(tokenFile); err != nil {
		return nil, err
	}
	return &gate{registry: registry{sessions: make(map[digest]*entry)}, tokenFile: tokenFile, next: next, now: time.Now}, nil
}

func localHost(host string) bool {
	if host == "[::1]" {
		return true
	}
	if h, port, err := net.SplitHostPort(host); err == nil {
		n, e := strconv.ParseUint(port, 10, 16)
		if e != nil || n == 0 {
			return false
		}
		host = h
	}
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1"
}

func localPeer(r *http.Request) (string, bool) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || (peer != "127.0.0.1" && peer != "::1") || !localHost(r.Host) {
		return "", false
	}
	// This is a loopback listener, not a reverse-proxy or external deployment mode.
	for _, k := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-IP"} {
		if len(r.Header.Values(k)) != 0 {
			return "", false
		}
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || (len(origins) == 1 && !strings.EqualFold(origins[0], "http://"+r.Host)) {
		return "", false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "none", "same-origin":
		return peer, true
	default:
		return "", false
	}
}

var securityHeaders = [...]struct{ key, value string }{
	{"Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'; require-trusted-types-for 'script'"},
	{"X-Content-Type-Options", "nosniff"},
	{"X-Frame-Options", "DENY"},
	{"Cross-Origin-Opener-Policy", "same-origin"},
	{"Cross-Origin-Resource-Policy", "same-origin"},
	{"Permissions-Policy", "accelerometer=(), bluetooth=(), browsing-topics=(), camera=(), display-capture=(self), geolocation=(), gyroscope=(), hid=(), interest-cohort=(), magnetometer=(), microphone=(), midi=(), payment=(), serial=(), usb=()"},
	{"Referrer-Policy", "no-referrer"},
	{"X-Permitted-Cross-Domain-Policies", "none"},
	{"Cache-Control", "no-store"},
	{"Link", `<https://github.com/salman0ansari/noust-go>; rel="source"`},
}

// One allocation per request, not one per header. Each field has its own
// capacity-limited slice: the writer may freely change or append values.
func harden(h http.Header) {
	values := make([]string, len(securityHeaders))
	for i, field := range securityHeaders {
		values[i] = field.value
		h[field.key] = values[i : i+1 : i+1]
	}
}

func segment(p, prefix string) bool { return p == prefix || strings.HasPrefix(p, prefix+"/") }

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	harden(w.Header())
	p := r.URL.Path
	api := segment(p, "/api")
	if api {
		w.Header().Set("X-Noust-Api-Version", "1")
	}
	peer, ok := localPeer(r)
	if !ok {
		refuse(w, 403, "forbidden", "Only same-origin loopback requests are accepted")
		return
	}
	// Never let a second path normalization reinterpret a public path as an API route.
	if !strings.HasPrefix(p, "/") || strings.TrimSuffix(p, "/") != strings.TrimSuffix(path.Clean(p), "/") ||
		strings.ContainsAny(p, "\\\x00") || strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
		refuse(w, 400, "validation_error", "Invalid path")
		return
	}
	if !api {
		if r.Method != "GET" && r.Method != "HEAD" {
			refuse(w, 405, "validation_error", "Method not allowed")
			return
		}
		g.next.ServeHTTP(w, r)
		return
	}
	if segment(p, "/api/v1") {
		p = "/api" + strings.TrimPrefix(p, "/api/v1")
		r = r.Clone(r.Context())
		r.URL.Path = p
		r.URL.RawPath = ""
	}
	if r.ContentLength > maxBody {
		refuse(w, 413, "payload_too_large", "Request body too large")
		return
	}
	now := g.now()
	if r.Method == "POST" && p == "/api/auth/login" {
		g.login(w, r, peer, now)
		return
	}
	generation, err := readToken(g.tokenFile)
	if err != nil {
		refuse(w, 503, "unavailable", "Viewer credential is unavailable")
		return
	}
	principal, ok := g.authenticate(w, r, peer, generation, now)
	if !ok {
		return
	}
	if r.Method == "GET" {
		switch p {
		case "/api/auth/session":
			bootstrap(w, principal)
			return
		case "/api/auth/sign-in/appearance":
			writeJSON(w, 200, fields{"image": nil, "limits": fields{"bytes": 1048576, "side": 4096, "alt_chars": 120, "types": []string{"image/png", "image/jpeg", "image/webp"}}})
			return
		case "/api/auth/oidc/providers":
			writeJSON(w, 200, fields{"providers": []string{}, "local_login": false, "password_reset": false})
			return
		}
	}
	if principal.sid == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		refuse(w, 401, "unauthorized", "Not authenticated")
		return
	}
	if r.Method == "POST" && p == "/api/auth/logout" {
		if principal.sid != "master" {
			if !principal.validCSRF(r) {
				refuse(w, 403, "forbidden", "Missing or invalid CSRF token")
				return
			}
			g.Lock()
			delete(g.sessions, principal.key)
			g.Unlock()
		}
		setCookies(w, "", "", -1)
		writeJSON(w, 200, fields{"success": true, "message": "Logged out successfully"})
		return
	}
	if prefix, others, handled := revocationRoute(r.Method, p); handled {
		g.revokeSessions(w, r, principal, prefix, others)
		return
	}
	if r.Method != "GET" {
		refuse(w, 405, "validation_error", "This snapshot is read-only")
		return
	}
	switch p {
	case "/api/auth/verify":
		var expiry any
		if !principal.expires.IsZero() {
			expiry = principal.expires.Unix()
		}
		writeJSON(w, 200, fields{"valid": true, "session_id": principal.sid, "expires_at": expiry})
	case "/api/auth/sessions":
		g.listSessions(w, principal, now)
	default:
		g.next.ServeHTTP(w, r)
	}
}

func setCookies(w http.ResponseWriter, token, csrf string, age int) {
	for _, c := range []*http.Cookie{
		{Name: sessionCookie, Value: token, HttpOnly: true},
		{Name: csrfCookie, Value: csrf},
	} {
		c.Path = "/"
		c.MaxAge = age
		c.SameSite = http.SameSiteStrictMode
		// Plain HTTP is intentionally restricted to an unproxied loopback listener.
		http.SetCookie(w, c)
	}
}

type loginRequest struct {
	Token    string `json:"token"`
	Bearer   bool   `json:"bearer"`
	Username string `json:"username"`
	Password string `json:"password"`
	TOTP     string `json:"totp_code"`
}

func (g *gate) login(w http.ResponseWriter, r *http.Request, peer string, now time.Time) {
	g.Lock()
	allowed := g.anon.allow(w.Header(), anonymousLimit, now)
	locked := g.locked(w.Header(), now)
	g.Unlock()
	if locked {
		refuse(w, 429, "locked_out", "Too many failed attempts")
		return
	}
	if !allowed {
		refuse(w, 429, "rate_limited", "Too many requests")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		refuse(w, 415, "validation_error", "Expected application/json")
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuse(w, 413, "payload_too_large", "Request body too large")
		} else {
			refuse(w, 400, "validation_error", "Could not read body")
		}
		return
	}
	defer clear(b)
	var req loginRequest
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(&struct{}{}) != io.EOF || len(req.Token) > 512 {
		refuse(w, 422, "validation_error", "Invalid viewer sign-in body")
		return
	}
	generation, err := readToken(g.tokenFile)
	if err != nil {
		refuse(w, 503, "unavailable", "Viewer credential is unavailable")
		return
	}
	supplied := sha256.Sum256([]byte(req.Token))
	g.Lock()
	if g.locked(w.Header(), now) {
		g.Unlock()
		refuse(w, 429, "locked_out", "Too many failed attempts")
		return
	}
	if req.Username != "" || req.Password != "" || req.TOTP != "" || subtle.ConstantTimeCompare(generation[:], supplied[:]) != 1 {
		g.failed(now)
		g.Unlock()
		if req.Username != "" || req.Password != "" {
			refuse(w, 401, "invalid_credentials", "Account sign-in is not available in the snapshot viewer")
		} else {
			refuse(w, 401, "invalid_token", "Invalid access token")
		}
		return
	}
	g.failures = 0
	_, token, csrf, err := g.issue(now, peer, generation)
	g.Unlock()
	if err != nil {
		refuse(w, 503, "unavailable", "Could not create a session")
		return
	}
	const maxAge = int(lifetime / time.Second)
	setCookies(w, token, csrf, maxAge)
	var responseToken any
	if req.Bearer {
		responseToken = token
	}
	writeJSON(w, 200, fields{
		"success": true, "expires_in": maxAge, "csrf_token": csrf, "session_token": responseToken,
		"account": nil, "grant": nil, "previous_login_at": nil, "previous_login_ip": nil, "failures_since": nil,
		"last_failure_at": nil, "last_failure_ip": nil, "mfa_required": false, "notice_pending": false, "second_factor": nil,
	})
}

type fields map[string]any

func bootstrap(w http.ResponseWriter, s session) {
	body := fields{
		"authenticated": s.sid != "", "scope": nil, "expires_at": nil, "elevated_until": nil, "totp_enabled": false,
		"hostname": label, "version": "", "csrf_header": csrfHeader, "csrf_cookie": csrfCookie, "central": nil,
		"assistant": nil, "login_label": label, "account": nil, "role": nil, "roles": []string{}, "grant": nil,
		"permissions": []string{}, "mfa_required": false, "notice": nil, "accounts_exist": false, "first_start": nil,
		"security_profile": nil, "idle_minutes": nil, "elevation_factors": []string{}, "elevation_requires_password": false,
		"elevation_idle_minutes": nil, "elevation_max_minutes": nil,
	}
	if s.sid != "" {
		body["scope"] = "read"
		body["version"] = Version
		body["idle_minutes"] = int(idle / time.Minute)
		body["permissions"] = []string{"apps.read", "self", "teams.read"}
		if !s.expires.IsZero() {
			body["expires_at"] = s.expires.UTC().Format(time.RFC3339)
		}
	}
	writeJSON(w, 200, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, code, detail string) {
	refuseWithHint(w, status, code, detail, nil)
}

func refuseWithHint(w http.ResponseWriter, status int, code, detail string, hint any) {
	writeJSON(w, status, fields{"error": code, "detail": detail, "hint": hint, "fields": nil, "output": nil, "coded": nil, "notes_coded": []any{}})
}
