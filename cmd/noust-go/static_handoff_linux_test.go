// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/manifest"
	"github.com/salman0ansari/noust-go/internal/release"
)

// This file is test-only. No account supplied by a manifest, command, HTTP
// client or database is trusted here. The fixture owns the complete mapping
// from an inert domain to an environment and private workspace.
const fixtureApp = "shop.example.test"

func fixtureGrant(t *testing.T, granted bool) accessgo.Policy {
	t.Helper()
	account := accessgo.Account{ID: 12, Status: "active", Roles: []string{"viewer"}}
	if granted {
		account.Bindings = []accessgo.Binding{{
			AccountID: 12, Scope: accessgo.Scope{Kind: accessgo.Environment, ID: 3}, Role: "operator",
		}}
	}
	p, err := accessgo.Compile(account, []accessgo.Role{{Name: "viewer", Kind: "seeded"}},
		accessgo.Hierarchy{Teams: []int64{1}, ProjectTeam: map[int64]int64{2: 1}, EnvironmentProject: map[int64]int64{3: 2, 4: 2}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStaticHandoff(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("must run unprivileged")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The inert source is descriptive only. Never derive a build, a path,
	// authorization or a byte pin from the manifest or the plan digest.
	doc, err := manifest.ParseYAML([]byte(`version: 1
applications:
- domain: shop.example.test
  type: static
  source: https://example.test/shop.git
`))
	if err != nil || doc.Summary().Applications != 1 {
		t.Fatal("invalid synthetic document")
	}
	plan, err := doc.Preview(manifest.EmptyInventory())
	if err != nil || len(plan.Actions) != 1 || len(plan.Warnings) != 0 || plan.Actions[0].Kind != "app.create" ||
		plan.Actions[0].Target != fixtureApp || plan.Actions[0].Unverified || plan.Actions[0].Server != "" {
		t.Fatal("unexpected dry plan")
	}
	t.Log("YAML plan: one app.create, hypothetical empty inventory; no apply")

	area := t.TempDir()
	src := release.Source{Dir: filepath.Join(area, "dist")}
	root := filepath.Join(area, "workspace")
	w := release.PrivateWorkspace{Root: root}
	if err := os.Mkdir(src.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := w.Init(ctx); err != nil {
		t.Fatal(err)
	}

	target := accessgo.Scope{Kind: accessgo.Environment, ID: 3}
	sibling := accessgo.Scope{Kind: accessgo.Environment, ID: 4}
	// A fresh trusted snapshot is checked for each attempted transition.
	// No policy decision in this test is available to a live request.
	transition := func(granted bool, act func() (release.Proof, error)) (release.Proof, bool) {
		t.Helper()
		p := fixtureGrant(t, granted)
		if p.Can(sibling, accessgo.AppsDeploy) || p.CanInstance(accessgo.AppsDeploy) {
			t.Fatal("fixture grant escaped its environment")
		}
		if !p.Can(target, accessgo.AppsDeploy) {
			return release.Proof{}, false
		}
		result, err := act()
		if err != nil {
			t.Fatal(err)
		}
		return result, true
	}
	publish := func(body, expected string) release.Proof {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src.Dir, "index.html"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		review, err := w.Plan(ctx, src)
		tree := fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body)
		treePin := fmt.Sprintf("%x", sha256.Sum256([]byte(tree)))
		indexPin := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		if err != nil || review.ExpectedCurrent != expected || review.SHA256 != treePin || review.IndexSHA256 != indexPin {
			t.Fatal("review did not bind the expected selection and exact fixture bytes")
		}
		apply := func() (release.Proof, error) { return w.Publish(ctx, src, review) }
		if _, ok := transition(false, apply); ok {
			t.Fatal("unassigned account published")
		}
		if before, err := w.Inspect(ctx); err != nil || before.Current != expected {
			t.Fatal("denied transition changed selection")
		}
		got, ok := transition(true, apply)
		if !ok || !got.Changed || got.Current == expected || got.Previous != expected || got.IndexSHA256 != indexPin || got.SHA256 != treePin {
			t.Fatal("selection proof mismatch")
		}
		if _, err := apply(); err == nil {
			t.Fatal("stale review replayed")
		}
		checkFixtureGET(t, ctx, w, got, body)
		return got
	}
	first := publish("first", "")
	second := publish("second", first.Current)
	w = release.PrivateWorkspace{Root: root}
	checkFixtureGET(t, ctx, w, second, "second")
	back := func() (release.Proof, error) { return w.Rollback(ctx, second.Current, first.Current) }
	if _, ok := transition(false, back); ok {
		t.Fatal("revoked account rolled back")
	}
	if _, _, err := w.VerifiedIndex(ctx, first.Current); err == nil {
		t.Fatal("stale selection accepted")
	}
	restored, ok := transition(true, back)
	if !ok || restored.Previous != second.Current || !restored.Changed || restored.Current != first.Current ||
		restored.SHA256 != first.SHA256 || restored.IndexSHA256 != first.IndexSHA256 {
		t.Fatal("original receipt not restored")
	}
	checkFixtureGET(t, ctx, w, restored, "first")
	t.Log("sibling, missing and revoked grant denials; two publications, reopen, confirmed rollback")
}

// Only the two literal test strings may cross this ephemeral loopback socket.
// Production review, publish and inspect operations never open a listener.
func checkFixtureGET(t *testing.T, ctx context.Context, w release.PrivateWorkspace, proof release.Proof, expected string) {
	t.Helper()
	if expected != "first" && expected != "second" {
		t.Fatal("not a synthetic fixture")
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	auth := "Bearer " + hex.EncodeToString(secret[:])
	server := httptest.NewUnstartedServer(nil)
	host := server.Listener.Addr().String()
	server.Config.ReadHeaderTimeout = 2 * time.Second
	server.Config.WriteTimeout = 2 * time.Second
	server.Config.Handler = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		h := out.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("X-Content-Type-Options", "nosniff")
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !peer.Addr().IsLoopback() || r.Host != host || r.Method != "GET" || r.RequestURI != "/" ||
			len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(auth)) != 1 {
			out.WriteHeader(http.StatusForbidden)
			return
		}
		body, selected, err := w.VerifiedIndex(r.Context(), proof.Current)
		if err != nil || string(body) != expected || selected.SHA256 != proof.SHA256 || selected.IndexSHA256 != proof.IndexSHA256 {
			out.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = out.Write(body)
	})
	server.Start()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, tt := range []struct {
		method, path, host, credential string
		want                           int
	}{
		{"GET", "/", host, "", 403}, {"POST", "/", host, auth, 403}, {"GET", "/other", host, auth, 403},
		{"GET", "/", "elsewhere.example.test", auth, 403}, {"GET", "/", host, auth, 200},
	} {
		req, err := http.NewRequestWithContext(ctx, tt.method, server.URL+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tt.host
		if tt.credential != "" {
			req.Header.Set("Authorization", tt.credential)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32))
		resp.Body.Close()
		if err != nil || resp.StatusCode != tt.want || resp.Header.Get("Cache-Control") != "no-store" ||
			(tt.want == 403 && len(body) != 0) || (tt.want == 200 && (string(body) != expected ||
			fmt.Sprintf("%x", sha256.Sum256(body)) != proof.IndexSHA256)) {
			t.Fatal("loopback proof failed")
		}
	}
	t.Logf("test-only loopback GET /: %d bytes, sha256=%s; four negative controls", len(expected), proof.IndexSHA256)
}
