// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	viewerProcessApp  = "/api/apps/app.example.test"
	viewerProcessCSRF = "X-Noust-CSRF"
)

type viewerProcessClient struct {
	http   *http.Client
	csrf   string
	minted string
	prefix string
}

type viewerProcessSessionList struct {
	Active int `json:"active_sessions"`
	Rows   []struct {
		Prefix  string `json:"sid_prefix"`
		Current bool   `json:"is_current"`
	} `json:"sessions"`
}

func viewerProcessHTTP(t *testing.T, jar bool) *http.Client {
	t.Helper()
	// No system proxy, public network, redirect, or ambient cookie jar.
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(address)
			if err != nil || host != "127.0.0.1" {
				return nil, fmt.Errorf("viewer process test requires explicit IPv4 loopback")
			}
			return (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp4", address)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	c := &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if jar {
		j, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal("cannot make isolated cookie jar")
		}
		c.Jar = j
	}
	return c
}

func viewerProcessRequest(t *testing.T, c *http.Client, base, method, endpoint, csrf, bearer string, input []byte, expected int) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, base+endpoint, bytes.NewReader(input))
	if err != nil {
		t.Fatal("cannot initialize legitimate viewer request")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", base)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set(viewerProcessCSRF, csrf)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("viewer %s request did not complete (wanted %d)", method, expected)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
	if err != nil || len(body) > 64<<10 || !json.Valid(body) || resp.StatusCode != expected {
		// Do not emit decoder errors, request/response bodies, or any cookies:
		// the login body and response legitimately contain local secrets.
		t.Fatalf("viewer %s %s status %d, wanted %d, or invalid JSON", method, endpoint, resp.StatusCode, expected)
	}
	if expected >= 400 {
		var e struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(body, &e) != nil || len(e.Error) == 0 || string(e.Error) == "null" {
			t.Fatal("viewer refusal missing a machine-readable error")
		}
	}
	return body, resp.Header
}

func viewerProcessLogin(t *testing.T, base, token string, bearer bool) viewerProcessClient {
	t.Helper()
	c := viewerProcessHTTP(t, true)
	b, err := json.Marshal(map[string]any{"token": token, "bearer": bearer})
	if err != nil {
		t.Fatal("could not prepare synthetic login")
	}
	body, _ := viewerProcessRequest(t, c, base, http.MethodPost, "/api/auth/login", "", "", b, 200)
	var out struct {
		Success bool   `json:"success"`
		CSRF    string `json:"csrf_token"`
		Minted  string `json:"session_token"`
	}
	if json.Unmarshal(body, &out) != nil || !out.Success || out.CSRF == "" || (out.Minted != "") != bearer ||
		out.CSRF == token || out.Minted == token || bytes.Contains(body, []byte(token)) {
		t.Fatal("unexpected synthetic viewer login result")
	}
	origin, err := url.Parse(base)
	if err != nil {
		t.Fatal("invalid local origin")
	}
	var sessionCookie, csrfCookie string
	for _, ck := range c.Jar.Cookies(origin) {
		switch ck.Name {
		case "noust_go_session":
			sessionCookie = ck.Value
		case "noust_go_csrf":
			csrfCookie = ck.Value
		}
	}
	if sessionCookie == "" || sessionCookie == token || csrfCookie != out.CSRF ||
		(bearer && out.Minted != sessionCookie) ||
		(!bearer && bytes.Contains(body, []byte(sessionCookie))) {
		t.Fatal("cookie jar does not match the legitimate login")
	}
	return viewerProcessClient{http: c, csrf: out.CSRF, minted: out.Minted}
}

func viewerProcessList(t *testing.T, base string, c viewerProcessClient, size int) (string, map[string]bool) {
	t.Helper()
	body, _ := viewerProcessRequest(t, c.http, base, http.MethodGet, "/api/v1/auth/sessions", "", "", nil, 200)
	var sessions viewerProcessSessionList
	if json.Unmarshal(body, &sessions) != nil || sessions.Active != size || len(sessions.Rows) != size {
		t.Fatal("unexpected visible session count")
	}
	current := ""
	seen := map[string]bool{}
	for _, row := range sessions.Rows {
		if !viewerDisplayPrefix.MatchString(row.Prefix) || seen[row.Prefix] {
			t.Fatal("session list returned an invalid/ambiguous displayed identifier")
		}
		seen[row.Prefix] = true
		if row.Current {
			if current != "" {
				t.Fatal("more than one current session")
			}
			current = row.Prefix
		}
	}
	if current == "" {
		t.Fatal("issued session not shown as current")
	}
	return current, seen
}

var viewerDisplayPrefix = regexp.MustCompile("^[0-9a-f]{12}$")

func startViewerProcess(t *testing.T, binary, dataDir, tokenFile string) (string, func()) {
	t.Helper()
	// web start requires an explicit nonzero port. Test-process owns the
	// nominated ephemeral port initially; verify the child itself reports
	// having bound it before *any* requests, so a competing listener is
	// never contacted. Do not bind to a wildcard, proxy, or fixed live port.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot nominate a private loopback port")
	}
	port := l.Addr().(*net.TCPAddr).Port
	if l.Close() != nil {
		t.Fatal("cannot close the port nomination socket")
	}
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	cmd := exec.CommandContext(ctx, binary, "web", "start", "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--token-file", tokenFile)
	home := t.TempDir()
	cmd.Dir = home
	cmd.Env = []string{"PATH=", "LC_ALL=C", "TZ=UTC", "HOME=" + home, "NOUST_DATA_DIR=" + dataDir,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_DATA_HOME=" + filepath.Join(home, "data")}
	cmd.Stderr = io.Discard
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		t.Fatal("cannot launch the verified native viewer binary")
	}
	line := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(out)
		s.Scan()
		line <- s.Text()
		for s.Scan() {
		}
	}()
	stopped := false
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		cancel()
		if !stopped {
			select {
			case <-done:
			case <-time.After(8 * time.Second):
				t.Error("viewer process did not exit on test cleanup")
			}
		}
	})
	select {
	case message := <-line:
		if message != "Read-only snapshot: "+base+"/login?with=token&next=/apps" {
			t.Fatal("native viewer did not bind the nominated loopback port")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("native viewer startup deadline")
	}
	return base, func() {
		t.Helper()
		if cmd.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("native viewer refused TERM")
		}
		select {
		case err := <-done:
			stopped = true
			if err != nil {
				t.Fatal("viewer did not exit gracefully")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("native viewer did not drain after TERM")
		}
		for _, leaf := range []string{"config", "data"} {
			if _, err := os.Lstat(filepath.Join(home, leaf)); !os.IsNotExist(err) {
				t.Fatal("viewer used ambient home state")
			}
		}
	}
}

// Native ELF only (the application fixture already exists in main_test.go).
// This verifies the real HTTP boundary, not React interactions. The two
// opt-in variables identify an independently built or installed CLI.
func TestNativeViewerSessionRevocationProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_VIEWER_CLI"), os.Getenv("NOUST_TEST_VIEWER_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("provide the SHA-256-pinned native viewer CLI")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	tokenFile, token := fixture(t)
	dataDir := filepath.Dir(tokenFile)
	snapshot := filepath.Join(dataDir, "state", "noust.db")
	before, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal("cannot pin closed synthetic fixture")
	}
	base, stop := startViewerProcess(t, bin, dataDir, tokenFile)
	anon := viewerProcessHTTP(t, false)
	viewerProcessRequest(t, anon, base, http.MethodGet, "/health", "", "", nil, 200)
	a := viewerProcessLogin(t, base, token, true)
	b := viewerProcessLogin(t, base, token, false)
	c := viewerProcessLogin(t, base, token, false)
	a.prefix, _ = viewerProcessList(t, base, a, 3)
	b.prefix, _ = viewerProcessList(t, base, b, 3)
	c.prefix, _ = viewerProcessList(t, base, c, 3)
	if a.prefix == b.prefix || a.prefix == c.prefix || b.prefix == c.prefix {
		t.Fatal("the three jars did not mint distinct visible sessions")
	}
	data, _ := viewerProcessRequest(t, a.http, base, http.MethodGet, viewerProcessApp, "", "", nil, 200)
	var known struct {
		Domain  string `json:"domain"`
		AppType string `json:"app_type"`
		Port    int    `json:"port"`
	}
	if json.Unmarshal(data, &known) != nil || known.Domain != "app.example.test" || known.AppType != "python" || known.Port != 9050 {
		t.Fatal("wrong protected fixture response")
	}
	app := func(session viewerProcessClient, want int) {
		t.Helper()
		body, _ := viewerProcessRequest(t, session.http, base, http.MethodGet, viewerProcessApp, "", "", nil, want)
		if (want == 200 && !bytes.Equal(data, body)) || (want != 200 && bytes.Contains(body, []byte(known.Domain))) {
			t.Fatal("protected dataset failed exact comparison or leaked on refusal")
		}
	}
	mutate := func(cl *http.Client, method, path, csrf, bearer string, status int) []byte {
		t.Helper()
		body, h := viewerProcessRequest(t, cl, base, method, path, csrf, bearer, nil, status)
		if len(h.Values("Set-Cookie")) != 0 {
			t.Fatal("remote session action changed cookies")
		}
		return body
	}
	app(a, 200)
	app(b, 200)
	app(c, 200)
	del := "/api/v1/auth/sessions/"
	bulk := "/api/auth/sessions/revoke-others"
	mutate(a.http, http.MethodDelete, del+a.prefix, a.csrf, "", 400)
	mutate(a.http, http.MethodDelete, del+b.prefix, "", "", 403)
	mutate(a.http, http.MethodDelete, del+b.prefix, b.csrf, "", 403)
	mutate(a.http, http.MethodDelete, del+"bad", a.csrf, "", 400)
	unknown := "000000000000"
	for n := 0; unknown == a.prefix || unknown == b.prefix || unknown == c.prefix; n++ {
		unknown = fmt.Sprintf("%012x", n+1)
	}
	mutate(a.http, http.MethodDelete, del+unknown, a.csrf, "", 404)
	mutate(anon, http.MethodDelete, del+b.prefix, a.csrf, token, 400)
	mutate(anon, http.MethodPost, bulk, a.csrf, token, 400)
	mutate(anon, http.MethodDelete, del+b.prefix, a.csrf, "", 401)
	mutate(a.http, http.MethodPost, bulk, "", "", 403)
	mutate(a.http, http.MethodPost, "/api/auth/sessions/revoke-all", a.csrf, "", 405)
	app(a, 200)
	app(b, 200)
	app(c, 200)

	var one struct {
		Success bool   `json:"success"`
		Revoked string `json:"revoked"`
	}
	if json.Unmarshal(mutate(a.http, http.MethodDelete, del+b.prefix, a.csrf, "", 200), &one) != nil ||
		!one.Success || one.Revoked != b.prefix {
		t.Fatal("revocation did not confirm the selected displayed session")
	}
	app(b, 401)
	app(a, 200)
	app(c, 200)
	_, visible := viewerProcessList(t, base, a, 2)
	if visible[b.prefix] || !visible[a.prefix] || !visible[c.prefix] {
		t.Fatal("list changed for the wrong sessions")
	}
	mutate(b.http, http.MethodDelete, del+c.prefix, b.csrf, "", 401)
	mutate(a.http, http.MethodDelete, del+b.prefix, a.csrf, "", 404)

	var all struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	// Use A's minted session bearer, without cookies, to exercise the same
	// session identity through the other supported client authentication.
	if json.Unmarshal(mutate(anon, http.MethodPost, bulk, a.csrf, a.minted, 200), &all) != nil ||
		!all.Success || all.Message != "Revoked 1 other session(s)" {
		t.Fatal("bulk action did not report exactly the remaining other session")
	}
	app(c, 401)
	app(a, 200)
	current, remaining := viewerProcessList(t, base, a, 1)
	if current != a.prefix || !remaining[a.prefix] {
		t.Fatal("bulk action revoked the requesting viewer")
	}
	_, logout := viewerProcessRequest(t, a.http, base, http.MethodPost, "/api/auth/logout", a.csrf, "", nil, 200)
	expired := 0
	for _, raw := range logout.Values("Set-Cookie") {
		name, _, ok := strings.Cut(raw, "=")
		if ok && (name == "noust_go_session" || name == "noust_go_csrf") && strings.Contains(raw, "Max-Age=0") {
			expired++
		}
	}
	if expired != 2 {
		t.Fatal("existing logout did not expire both local cookies")
	}
	app(a, 401)
	viewerProcessRequest(t, anon, base, http.MethodGet, viewerProcessApp, "", a.minted, nil, 401)

	stop()
	after, err := os.ReadFile(snapshot)
	dir, dirErr := os.ReadDir(filepath.Dir(snapshot))
	if err != nil || dirErr != nil || !bytes.Equal(before, after) || len(dir) != 1 || dir[0].Name() != "noust.db" {
		t.Fatal("viewer modified the closed SQLite fixture or left sidecars")
	}
}
