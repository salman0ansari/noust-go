// SPDX-License-Identifier: AGPL-3.0-or-later

package staticserve

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/release"
)

var bg = context.Background()

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	w   release.PrivateWorkspace
	src release.Source
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary account")
	}
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	f := fixture{release.PrivateWorkspace{Root: filepath.Join(dir, "workspace")}, release.Source{Dir: filepath.Join(dir, "dist")}}
	check(t, os.Mkdir(f.src.Dir, 0700))
	check(t, f.w.Init(bg))
	return f
}

func (f fixture) publish(t *testing.T, body string) Approval {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(f.src.Dir, "index.html"), []byte(body), 0600))
	pin, err := f.w.Plan(bg, f.src)
	check(t, err)
	// Independently compute both expected digests. Never approve the file
	// merely because the workspace claims it is the current selection.
	tree := fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body)
	treeSum := sha256.Sum256([]byte(tree))
	indexSum := sha256.Sum256([]byte(body))
	if pin.SHA256 != hex.EncodeToString(treeSum[:]) || pin.IndexSHA256 != hex.EncodeToString(indexSum[:]) {
		t.Fatal("unexpected synthetic fixture")
	}
	p, err := f.w.Publish(bg, f.src, pin)
	check(t, err)
	return Approval{f.w, p.Current, pin.SHA256, pin.IndexSHA256}
}

type probe struct {
	client  *http.Client
	server  *httptest.Server
	preview *Preview
}

func start(t *testing.T, a Approval) probe {
	t.Helper()
	// Only literal synthetic bytes may ever cross the test-only socket.
	first, second := sha256.Sum256([]byte("first")), sha256.Sum256([]byte("second"))
	if a.IndexSHA256 != hex.EncodeToString(first[:]) && a.IndexSHA256 != hex.EncodeToString(second[:]) {
		t.Fatal("not an approved synthetic index")
	}
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	addr, err := netip.ParseAddrPort(server.Listener.Addr().String())
	check(t, err)
	if !addr.Addr().IsLoopback() || addr.Port() < 1024 {
		t.Fatal("expected ephemeral loopback")
	}
	p, err := New(bg, a, addr)
	check(t, err)
	server.Config.Handler = p
	server.Config.DisableGeneralOptionsHandler = true
	server.Config.ReadHeaderTimeout = 2 * time.Second
	server.Config.ReadTimeout = 2 * time.Second
	server.Config.WriteTimeout = 2 * time.Second
	server.Config.IdleTimeout = 2 * time.Second
	server.Config.MaxHeaderBytes = 4096
	server.Start()
	transport := &http.Transport{Proxy: nil, DisableCompression: true}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(func() { client.CloseIdleConnections(); check(t, p.Close()) })
	return probe{client, server, p}
}

func (p probe) request(t *testing.T, method, path string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, p.server.URL+path, nil)
	check(t, err)
	check(t, p.preview.Authorize(r))
	return r
}

func (p probe) expect(t *testing.T, r *http.Request, status int, body string) {
	t.Helper()
	resp, err := p.client.Do(r)
	// Never print a credential-bearing request, URL, or response object.
	if err != nil {
		t.Fatal("private loopback request failed")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32))
	check(t, err)
	h := resp.Header
	if resp.StatusCode != status || h.Get("Cache-Control") != "no-store" || h.Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Authorization") != "" || h.Get("Set-Cookie") != "" || h.Get("Location") != "" || h.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected private response status or headers: %d", resp.StatusCode)
	}
	if status != http.StatusOK {
		if len(b) != 0 || h.Get("X-Noust-Tree-SHA256") != "" || h.Get("Repr-Digest") != "" {
			t.Fatal("refusal disclosed data")
		}
		return
	}
	sum := sha256.Sum256([]byte(body))
	if h.Get("Repr-Digest") != "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":" ||
		h.Get("X-Noust-Tree-SHA256") != p.preview.state.approval.SHA256 || h.Get("Content-Length") != strconv.Itoa(len(body)) ||
		h.Get("Content-Disposition") != `attachment; filename="index.bin"` {
		t.Fatal("wrong content pins, type or length")
	}
	if r.Method == http.MethodHead {
		body = ""
	}
	if string(b) != body {
		t.Fatal("unexpected index bytes")
	}
}

func TestLoopbackRestartAndRollback(t *testing.T) {
	f := newFixture(t)
	first := f.publish(t, "first")
	before := start(t, first)
	before.expect(t, before.request(t, "GET", "/"), 200, "first")
	before.expect(t, before.request(t, "HEAD", "/index.html"), 200, "first")
	second := f.publish(t, "second")
	before.expect(t, before.request(t, "GET", "/"), 409, "")
	after := start(t, second)
	after.expect(t, after.request(t, "GET", "/index.html"), 200, "second")
	check(t, after.preview.Close())
	after.server.Close()
	reopened := second
	reopened.Workspace = release.PrivateWorkspace{Root: f.w.Root}
	restarted := start(t, reopened)
	restarted.expect(t, restarted.request(t, "GET", "/"), 200, "second")
	proof, err := reopened.Workspace.Rollback(bg, second.Current, first.Current)
	check(t, err)
	if proof.SHA256 != first.SHA256 || proof.IndexSHA256 != first.IndexSHA256 {
		t.Fatal("wrong restored pins")
	}
	restarted.expect(t, restarted.request(t, "GET", "/"), 409, "")
	old, err := http.NewRequest("GET", before.server.URL+"/", nil)
	check(t, err)
	if before.preview.Authorize(old) != ErrRequest {
		t.Fatal("observed-stale grant became valid after rollback")
	}
	restored := start(t, first)
	restored.expect(t, restored.request(t, "GET", "/"), 200, "first")
	t.Log("verified exact synthetic GET bytes: first -> second -> second after reopen -> first after rollback")
}

func TestLoopbackDenials(t *testing.T) {
	f := newFixture(t)
	s := start(t, f.publish(t, "first"))
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Add("Authorization", r.Header.Get("Authorization")) },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer untrusted") },
		func(r *http.Request) { r.Host = "other.example.test" },
		func(r *http.Request) { r.Header.Set("Origin", "http://other.example.test") },
		func(r *http.Request) { r.Header.Set("Cookie", "other-app=example") },
		func(r *http.Request) { r.Header.Set("Forwarded", "for=127.0.0.1") },
		func(r *http.Request) { r.Header.Set("Range", "bytes=0-2") },
		func(r *http.Request) { r.Method = "POST" },
		func(r *http.Request) { r.URL.RawQuery = "not=allowed" },
		func(r *http.Request) { r.URL.Path = "/other" },
	} {
		r := s.request(t, "GET", "/")
		mutate(r)
		s.expect(t, r, 403, "")
	}
	// No permanent revocation from an unauthenticated denial.
	s.expect(t, s.request(t, "GET", "/"), 200, "first")
}

var endpoint = netip.MustParseAddrPort("127.0.0.1:38111")

// In-memory requests get the same literal endpoint context as net/http.
// A direct call with no listener identity must fail.
func incoming(t *testing.T, p *Preview, path string) *http.Request {
	t.Helper()
	outbound, err := http.NewRequest("GET", "http://"+endpoint.String()+"/", nil)
	check(t, err)
	check(t, p.Authorize(outbound))
	ctx := context.WithValue(bg, http.LocalAddrContextKey, net.TCPAddrFromAddrPort(endpoint))
	r := httptest.NewRequestWithContext(ctx, "GET", path, nil)
	r.Header = outbound.Header.Clone()
	r.RemoteAddr = "127.0.0.1:45001"
	r.Host = endpoint.String()
	return r
}

func denied(t *testing.T, p *Preview, r *http.Request, want int) {
	t.Helper()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, r)
	if rec.Code != want || rec.Body.Len() != 0 || rec.Header().Get("Location") != "" || rec.Header().Get("Repr-Digest") != "" {
		t.Fatalf("wrong denial: got %d want %d", rec.Code, want)
	}
}
