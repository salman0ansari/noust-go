// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixture struct {
	*gate
	file, token string
	clock       time.Time
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{file: filepath.Join(t.TempDir(), "viewer"), clock: time.Unix(1767225600, 0)}
	f.rotate(t)
	h, err := New(f.file, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, fields{"path": r.URL.Path})
	}))
	if err != nil {
		t.Fatal(err)
	}
	f.gate = h.(*gate)
	f.now = func() time.Time { return f.clock }
	return f
}

func (f *fixture) rotate(t *testing.T) {
	t.Helper()
	token, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.token = token
}

func (f *fixture) request(method, path, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func (b *fixture) bearer(r *http.Request) { r.Header.Set("Authorization", "Bearer "+b.token) }

func expect(t *testing.T, w *httptest.ResponseRecorder, code int) fields {
	t.Helper()
	if w.Code != code {
		t.Fatalf("wanted %d, got %d", code, w.Code)
	}
	if w.Header().Get("X-Noust-API-Version") != "1" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing API hardening")
	}
	var body fields
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if code >= 400 && body["error"] == nil {
		t.Fatal("missing machine-readable error")
	}
	return body
}

func (f *fixture) login(t *testing.T, bearer bool) (string, string) {
	t.Helper()
	w := f.request("POST", "/api/v1/auth/login", fmt.Sprintf(`{"token":%q,"bearer":%t}`, f.token, bearer), nil)
	body := expect(t, w, 200)
	if body["success"] != true || strings.Contains(w.Body.String(), f.token) {
		t.Fatal("login leaked a viewer credential")
	}
	tokens := map[string]string{}
	for _, c := range w.Result().Cookies() {
		if c.Path != "/" || c.SameSite != http.SameSiteStrictMode || c.HttpOnly != (c.Name == sessionCookie) || c.MaxAge != int(lifetime/time.Second) {
			t.Fatal("cookie flags")
		}
		tokens[c.Name] = c.Value
	}
	token := tokens[sessionCookie]
	if token == "" || tokens[csrfCookie] == "" || tokens[csrfCookie] != body["csrf_token"] || token == f.token {
		t.Fatal("missing session values")
	}
	if (bearer && body["session_token"] != token) || (!bearer && (body["session_token"] != nil || strings.Contains(w.Body.String(), token))) {
		t.Fatal("unexpected session exposure")
	}
	return token, tokens[csrfCookie]
}

func cookie(value string) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookie, Value: value}) }
}

func TestAuthAliasesAndLocalOrigin(t *testing.T) {
	f := setup(t)
	for _, prefix := range []string{"/api", "/api/v1"} {
		anon := expect(t, f.request("GET", prefix+"/auth/session", "", nil), 200)
		if anon["authenticated"] != false || anon["version"] != "" || anon["csrf_cookie"] != csrfCookie {
			t.Fatal("bad bootstrap")
		}
		expect(t, f.request("GET", prefix+"/apps", "", nil), 401)
		data := expect(t, f.request("GET", prefix+"/apps", "", f.bearer), 200)
		if data["path"] != "/api/apps" {
			t.Fatal("version alias mismatch")
		}
		expect(t, f.request("POST", prefix+"/apps", "{}", f.bearer), 405)
		expect(t, f.request("GET", prefix+"/apps?token="+f.token, "", nil), 401)
		expect(t, f.request("GET", prefix+"/auth/verify", "", f.bearer), 200)
	}
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.Host = "console.example.test" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:3123" },
		func(r *http.Request) { r.Header.Set("Origin", "http://localhost:4111") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		expect(t, f.request("GET", "/api/apps", "", func(r *http.Request) { f.bearer(r); bad(r) }), 403)
	}
	for _, p := range []string{"/api/../x", "/api/v1//apps", "/api/v1/apps%2Ffoo"} {
		expect(t, f.request("GET", p, "", f.bearer), 400)
	}
	twice := expect(t, f.request("GET", "/api/v1/v1/apps", "", f.bearer), 200)
	if twice["path"] != "/api/v1/apps" {
		t.Fatal("stripped more than one alias")
	}
}

func TestSessionBoundAndRevoked(t *testing.T) {
	for _, v := range []bool{false, true} {
		t.Run(fmt.Sprintf("bearer=%t", v), func(t *testing.T) {
			f := setup(t)
			token, csrf := f.login(t, v)
			attach := cookie(token)
			if v {
				attach = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
			}
			auth := expect(t, f.request("GET", "/api/auth/session", "", attach), 200)
			if auth["authenticated"] != true || auth["scope"] != "read" || auth["elevated_until"] != nil {
				t.Fatal("invalid session privileges")
			}
			expect(t, f.request("GET", "/api/apps", "", func(r *http.Request) { attach(r); r.RemoteAddr = "[::1]:3000" }), 401)
			expect(t, f.request("GET", "/api/apps", "", func(r *http.Request) { attach(r); r.Header.Set("Authorization", "invalid") }), 401)
			sessions := expect(t, f.request("GET", "/api/auth/sessions", "", attach), 200)
			if sessions["active_sessions"] != 1.0 || sessions["current_session"] == token {
				t.Fatal("unsafe public session ID")
			}
			expect(t, f.request("POST", "/api/auth/logout", "", attach), 403)
			expect(t, f.request("POST", "/api/auth/logout", "", func(r *http.Request) { attach(r); r.Header.Set(csrfHeader, "invalid") }), 403)
			logout := f.request("POST", "/api/auth/logout", "", func(r *http.Request) { attach(r); r.Header.Set(csrfHeader, csrf) })
			expect(t, logout, 200)
			for _, c := range logout.Result().Cookies() {
				if c.MaxAge != -1 || c.Value != "" {
					t.Fatal("session was not cleared")
				}
			}
			expect(t, f.request("GET", "/api/apps", "", attach), 401)
		})
	}
}

func TestExpiryRotationAndOfflineCredentials(t *testing.T) {
	f := setup(t)
	old, _ := f.login(t, false)
	f.clock = f.clock.Add(idle)
	expect(t, f.request("GET", "/api/apps", "", cookie(old)), 401)
	current, _ := f.login(t, false)
	original := f.token
	f.rotate(t)
	expect(t, f.request("GET", "/api/apps", "", cookie(current)), 401)
	expect(t, f.request("GET", "/api/apps", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+original) }), 401)
	expect(t, f.request("GET", "/api/apps", "", f.bearer), 200)
	if err := os.Chmod(f.file, 0644); err != nil {
		t.Fatal(err)
	}
	expect(t, f.request("GET", "/api/apps", "", f.bearer), 503)
	if _, err := New(f.file, nil); err == nil {
		t.Fatal("nonprivate token accepted")
	}
}

func TestCredentialFileBoundary(t *testing.T) {
	f := setup(t)
	for _, bad := range []string{"viewer", "", strings.Repeat("f", 64), "weak", "noust_" + strings.Repeat("!", 43), strings.Repeat("x", 255)} {
		if err := os.WriteFile(f.file, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readToken(f.file); err == nil {
			t.Fatal("invalid credential accepted")
		}
	}
	f.rotate(t)
	alias := f.file + ".link"
	if err := os.Symlink(f.file, alias); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{alias, filepath.Base(f.file), filepath.Dir(f.file)} {
		if _, err := readToken(name); err == nil {
			t.Fatal("invalid file accepted")
		}
	}
}

func TestBurstLimitAndLockout(t *testing.T) {
	f := setup(t)
	for range maxAttempts {
		expect(t, f.request("POST", "/api/auth/login", `{"token":"wrong"}`, nil), 401)
	}
	limited := f.request("GET", "/api/v1/apps", "", f.bearer)
	if expect(t, limited, 429)["error"] != "locked_out" || limited.Header().Get("Retry-After") != "900" {
		t.Fatal("missing lockout")
	}
	f.clock = f.clock.Add(lockout)
	expect(t, f.request("GET", "/api/apps", "", f.bearer), 200)
	for range anonymousLimit {
		expect(t, f.request("GET", "/api/auth/session", "", nil), 200)
	}
	expect(t, f.request("GET", "/api/auth/session", "", nil), 429)
	expect(t, f.request("GET", "/api/apps", "", f.bearer), 200)
	f.clock = f.clock.Add(time.Minute)
	expect(t, f.request("GET", "/api/auth/session", "", nil), 200)
}

func TestLoginLimits(t *testing.T) {
	f := setup(t)
	for _, body := range []string{`{}`, `{"username":"demo","password":"unused"}`} {
		expect(t, f.request("POST", "/api/auth/login", body, nil), 401)
	}
	for _, body := range []string{`{}` + `{}`, `{"bad":true}`, `{"bearer":"true"}`} {
		expect(t, f.request("POST", "/api/auth/login", body, nil), 422)
	}
	expect(t, f.request("POST", "/api/auth/login", "{}", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), 415)
	expect(t, f.request("POST", "/api/auth/login", strings.Repeat("x", maxBody+1), func(r *http.Request) { r.ContentLength = -1 }), 413)
}

func TestConcurrentCredentials(t *testing.T) {
	f := setup(t)
	token, _ := f.login(t, false)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := f.request("GET", "/api/apps", "", cookie(token)); r.Code != 200 {
				t.Errorf("status %d", r.Code)
			}
		}()
	}
	wg.Wait()
}

func TestHardeningHeadersAreRequestLocal(t *testing.T) {
	first, second := make(http.Header), make(http.Header)
	harden(first)
	harden(second)
	for _, field := range securityHeaders {
		if got := first.Get(field.key); got != field.value {
			t.Fatalf("incorrect %s header", field.key)
		}
		first[field.key][0] = "changed"
		first.Add(field.key, "added")
		if got := second.Get(field.key); got != field.value {
			t.Fatalf("shared %s header", field.key)
		}
	}
}

func TestFreshTokenReadBoundaries(t *testing.T) {
	f := setup(t)
	want, err := readToken(f.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "\n", "\r", "\r\n"} {
		if err := os.WriteFile(f.file, []byte(f.token+suffix), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readToken(f.file); err != nil || got != want {
			t.Fatal("token mismatch")
		}
	}
	for _, size := range []int{0, 48, 66, 67, 68} {
		raw := (f.token + strings.Repeat("a", 68))[:size]
		if err := os.WriteFile(f.file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readToken(f.file); err == nil {
			t.Fatalf("accepted token of length %d", size)
		}
	}
}
