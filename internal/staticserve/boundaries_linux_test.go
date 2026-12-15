// SPDX-License-Identifier: AGPL-3.0-or-later

package staticserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExactEndpointAndPins(t *testing.T) {
	f := newFixture(t)
	approved := f.publish(t, "first")
	for _, addr := range []string{"127.0.0.1:0", "127.0.0.1:80", "0.0.0.0:8080", "127.0.0.2:8181",
		"[::]:9080", "[::ffff:127.0.0.1]:9080", "[::1%link]:9080", "192.0.2.1:8000"} {
		if _, err := New(bg, approved, netip.MustParseAddrPort(addr)); err != ErrApproval {
			t.Fatal("invalid endpoint accepted")
		}
	}
	for _, edit := range []func(*Approval){
		func(a *Approval) { a.Current = "" },
		func(a *Approval) { a.Workspace.Root = f.src.Dir },
		func(a *Approval) { a.Current = "20261213-000000-nogit" },
		func(a *Approval) { a.SHA256 = strings.Repeat("f", 64) },
		func(a *Approval) { a.IndexSHA256 = strings.Repeat("e", 64) },
	} {
		bad := approved
		edit(&bad)
		if _, err := New(bg, bad, endpoint); err != ErrApproval {
			t.Fatal("missing authorization pin accepted")
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := New(ctx, approved, endpoint); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled approval accepted")
	}
	v6 := netip.MustParseAddrPort("[::1]:8181")
	p, err := New(bg, approved, v6)
	check(t, err)
	defer p.Close()
	r, err := http.NewRequest("GET", "http://"+v6.String()+"/", nil)
	check(t, err)
	check(t, p.Authorize(r))
}

func TestNoRewritingOrOtherRoutes(t *testing.T) {
	f := newFixture(t)
	p, err := New(bg, f.publish(t, "first"), endpoint)
	check(t, err)
	defer p.Close()
	for _, path := range []string{
		"/?", "/?ignored=true", "/index.html?", "/index.HTML", "/index.html/", "//", "/./", "/../", "/a/../index.html",
		"/%69ndex.html", "/index%2ehtml", "/%2e%2e/", "/%2findex.html", "/%5Cindex.html", "/index.html%00",
		"/.noust-checkpoint", "/current/", "/releases/", "/assets/logo.svg", "/api", "http://127.0.0.1:38111/",
	} {
		denied(t, p, incoming(t, p, path), 403)
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Method = "OPTIONS" },
		func(r *http.Request) { r.Method = "PUT" },
		func(r *http.Request) { r.Host = "localhost:38111" },
		func(r *http.Request) { r.RemoteAddr = "[::1]:45001" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.10:45001" },
		func(r *http.Request) { r.RemoteAddr = "127.0.0.1:0" },
		func(r *http.Request) { r.RemoteAddr = "127.0.0.1" },
		func(r *http.Request) { r.RequestURI = "/index.html" },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Host", endpoint.String()) },
		func(r *http.Request) { r.Header.Set("Connection", "upgrade") },
		func(r *http.Request) { r.Header.Set("If-None-Match", "*") },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.ContentLength = 1 },
		func(r *http.Request) { r.TransferEncoding = []string{"chunked"} },
		func(r *http.Request) { *r = *r.WithContext(bg) },
		func(r *http.Request) {
			*r = *r.WithContext(context.WithValue(bg, http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}))
		},
	} {
		req := incoming(t, p, "/")
		change(req)
		denied(t, p, req, 403)
	}
}

func TestScopedCredential(t *testing.T) {
	f, g := newFixture(t), newFixture(t)
	a, b := f.publish(t, "first"), g.publish(t, "first")
	p, err := New(bg, a, endpoint)
	check(t, err)
	other, err := New(bg, b, endpoint)
	check(t, err)
	defer other.Close()
	reopened, err := New(bg, a, endpoint)
	check(t, err)
	defer reopened.Close()
	r := incoming(t, p, "/")
	// Even identical synthetic bytes on the same endpoint do not grant
	// access across apps, nor across reopenings of one private fixture.
	denied(t, other, r, 403)
	denied(t, reopened, r, 403)
	for _, value := range []any{a, p, *p} {
		serialized, err := json.Marshal(value)
		check(t, err)
		display := fmt.Sprintf("%v %+v %#v", value, value, value)
		if string(serialized) != "{}" || strings.Contains(display, f.w.Root) || strings.Contains(display, r.Header.Get("Authorization")) {
			t.Fatal("private binding disclosed")
		}
	}
	copyOfPreview := *p
	check(t, copyOfPreview.Close())
	denied(t, p, r, 403)
	var empty Preview
	denied(t, &empty, r, 403)
	check(t, empty.Close())
}

func TestOutboundIssuerRefusesOtherOrigins(t *testing.T) {
	f := newFixture(t)
	p, err := New(bg, f.publish(t, "first"), endpoint)
	check(t, err)
	defer p.Close()
	if p.Authorize(nil) != ErrRequest {
		t.Fatal("nil request")
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Method = "POST" },
		func(r *http.Request) { r.Host = "elsewhere.example.test" },
		func(r *http.Request) { r.URL.Host = "elsewhere.example.test" },
		func(r *http.Request) { r.Header.Set("Proxy-Authorization", "other") },
		func(r *http.Request) { r.URL.Scheme = "https" },
		func(r *http.Request) { r.URL.User = url.User("other") },
		func(r *http.Request) { r.URL.Path = "/other" },
		func(r *http.Request) { r.URL.Fragment = "ignored" },
		func(r *http.Request) { r.URL.ForceQuery = true },
		func(r *http.Request) { r.Response = &http.Response{StatusCode: 302} },
		func(r *http.Request) { r.RequestURI = "/" },
	} {
		r, err := http.NewRequest("GET", "http://"+endpoint.String()+"/", nil)
		check(t, err)
		change(r)
		if p.Authorize(r) != ErrRequest || r.Header.Get("Authorization") != "" {
			t.Fatal("credential left origin")
		}
	}
	r, err := http.NewRequest("HEAD", "http://"+endpoint.String()+"/index.html", nil)
	check(t, err)
	r.Header = nil
	check(t, p.Authorize(r))
	if p.Authorize(r) != ErrRequest {
		t.Fatal("overwrote an existing credential")
	}
}

func TestVerifyEveryReadAndRejectLinks(t *testing.T) {
	for _, mutation := range []string{"same-length", "added-asset", "index-symlink", "hardlink", "missing-receipt", "swapped-root"} {
		t.Run(mutation, func(t *testing.T) {
			f := newFixture(t)
			a := f.publish(t, "first")
			p, err := New(bg, a, endpoint)
			check(t, err)
			defer p.Close()
			r := incoming(t, p, "/")
			dir := filepath.Join(f.w.Root, "releases", a.Current)
			file := filepath.Join(dir, "index.html")
			switch mutation {
			case "same-length":
				check(t, os.WriteFile(file, []byte("other"), 0600))
			case "added-asset":
				check(t, os.WriteFile(filepath.Join(dir, "extra.css"), []byte("body{}"), 0600))
			case "index-symlink":
				check(t, os.Remove(file))
				check(t, os.Symlink(filepath.Join(f.src.Dir, "index.html"), file))
			case "hardlink":
				check(t, os.Link(file, filepath.Join(f.src.Dir, "copy")))
			case "missing-receipt":
				check(t, os.Remove(filepath.Join(f.w.Root, "served", a.Current)))
			case "swapped-root":
				check(t, os.Rename(f.w.Root, f.w.Root+"-retired"))
				check(t, f.w.Init(bg))
				f.publish(t, "first")
			}
			denied(t, p, r, 409)
			denied(t, p, r, 403)
		})
	}
}

func TestNeverRendersIndexOrQueuesExtraScans(t *testing.T) {
	// This case never opens a listener or a browser.
	f := newFixture(t)
	const body = "<html><p>synthetic</p></html>"
	a := f.publish(t, body)
	p, err := New(bg, a, endpoint)
	check(t, err)
	defer p.Close()
	request := incoming(t, p, "/")
	p.state.busy.Lock()
	denied(t, p, request, 503)
	p.state.busy.Unlock()
	out := httptest.NewRecorder()
	p.ServeHTTP(out, request)
	if out.Code != 200 || out.Body.String() != body || out.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(out.Header().Get("Content-Disposition"), "attachment;") || out.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("not an inert index response")
	}
}
