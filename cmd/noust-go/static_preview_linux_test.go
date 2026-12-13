// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo && (amd64 || arm64)

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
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
	"github.com/salman0ansari/noust-go/internal/siteplan"
	"github.com/salman0ansari/noust-go/internal/staticserve"
)

// Nothing from a real workspace, application account, HTTP caller or host
// configuration is used here. The template's address and root are just text.
func TestStaticPreview(t *testing.T) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		t.Skip("run as an ordinary user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := t.TempDir()
	if !strings.HasPrefix(base, "/tmp/") {
		t.Skip("set TMPDIR=/tmp")
	}
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	operator := recoveryPolicyFixture(t, base)
	owner := siteplan.Owner{ProjectID: operator.ProjectID, EnvironmentID: operator.EnvironmentID}
	w := release.PrivateWorkspace{Root: filepath.Join(base, "app")}
	if err := w.Init(ctx); err != nil {
		t.Fatal(err)
	}

	// recoveryStage independently pins both archive contents and index digest
	// for two literal fixture bodies. A review is not permission to activate.
	selectSite := func(body, current string) (staticserve.Approval, siteplan.Site, siteplan.Plan) {
		t.Helper()
		receipt := recoveryStage(t, ctx, base, w, operator, body, current)
		site := siteplan.Site{Owner: owner, Domain: operator.Domain, ReleaseID: receipt.ID,
			Indexed: []siteplan.Directory{siteplan.Root}, Publish: siteplan.Root}
		plan, err := siteplan.Preview(site)
		if err != nil || !plan.PreviewOnly || plan.Directory != siteplan.Root ||
			plan.Root != "/__noust_preview__/sites/static.example.test/current" ||
			strings.Contains(plan.Nginx, base) || siteplan.Verify(site, plan) != nil {
			t.Fatal("the declared fixture root did not round-trip")
		}
		wrong := site
		wrong.Owner.EnvironmentID++
		if siteplan.Verify(wrong, plan) == nil {
			t.Fatal("review trusted a different owner")
		}
		if !recoveryAllowed(ctx, operator) {
			t.Fatal("missing fixture decision")
		}
		selected, err := w.ActivateReviewed(ctx, receipt)
		if err != nil || selected.Current != plan.ReleaseID || selected.SHA256 != receipt.SHA256 ||
			selected.IndexSHA256 != receipt.IndexSHA256 {
			t.Fatal("unexpected selected release")
		}
		return staticserve.Approval{Workspace: w, Current: receipt.ID, SHA256: receipt.SHA256, IndexSHA256: receipt.IndexSHA256}, site, plan
	}

	// Only ever serve the designated synthetic index. Deliberately ignore
	// plan.Listen: tests use a distinct ephemeral, numeric loopback origin.
	probe := func(a staticserve.Approval, s siteplan.Site, p siteplan.Plan) func(string, bool, int, string) {
		t.Helper()
		if !recoveryAllowed(ctx, operator) || s.Owner != owner || s.Domain != operator.Domain ||
			s.ReleaseID != a.Current || s.Publish != siteplan.Root || siteplan.Verify(s, p) != nil {
			t.Fatal("fixture not approved for preview")
		}
		server := httptest.NewUnstartedServer(nil)
		t.Cleanup(server.Close)
		endpoint, err := netip.ParseAddrPort(server.Listener.Addr().String())
		if err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() < 1024 {
			t.Fatal("expected an ephemeral loopback endpoint")
		}
		preview, err := staticserve.New(ctx, a, endpoint)
		if err != nil {
			t.Fatal("failed to verify synthetic index")
		}
		t.Cleanup(func() { _ = preview.Close() })
		server.Config.Handler = preview
		server.Config.DisableGeneralOptionsHandler = true
		server.Config.ReadHeaderTimeout = 2 * time.Second
		server.Config.ReadTimeout = 2 * time.Second
		server.Config.WriteTimeout = 2 * time.Second
		server.Config.IdleTimeout = 2 * time.Second
		server.Config.MaxHeaderBytes = 4096
		server.Start()
		client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil, DisableCompression: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		t.Cleanup(client.CloseIdleConnections)
		return func(method string, allowed bool, want int, body string) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, method, server.URL+"/", nil)
			if err != nil || (allowed && preview.Authorize(req) != nil) {
				t.Fatal("could not prepare private probe")
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal("private loopback probe failed")
			}
			defer res.Body.Close()
			got, err := io.ReadAll(io.LimitReader(res.Body, 32))
			if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" ||
				res.Header.Get("Content-Type") != "application/octet-stream" || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
				!strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") || res.Header.Get("Authorization") != "" {
				t.Fatalf("unexpected response to %s (status %d)", method, res.StatusCode)
			}
			tree, digest := res.Header.Get("X-Noust-Tree-SHA256"), res.Header.Get("Repr-Digest")
			if want != http.StatusOK {
				if len(got) != 0 || tree != "" || digest != "" {
					t.Fatal("refusal exposed content")
				}
				return
			}
			sum := sha256.Sum256([]byte(body))
			if tree != a.SHA256 || digest != "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":" ||
				res.Header.Get("Content-Length") != strconv.Itoa(len(body)) {
				t.Fatal("fixture digest or length mismatch")
			}
			if method == http.MethodHead {
				body = ""
			}
			if string(got) != body {
				t.Fatal("unexpected fixture bytes")
			}
		}
	}
	first, firstSite, firstPlan := selectSite("first", "")
	before := probe(first, firstSite, firstPlan)
	before(http.MethodGet, false, http.StatusForbidden, "")
	before(http.MethodGet, true, http.StatusOK, "first")
	before(http.MethodHead, true, http.StatusOK, "first")
	second, secondSite, secondPlan := selectSite("second", first.Current)
	if firstPlan.Nginx != secondPlan.Nginx || firstPlan.ReviewSHA256 == secondPlan.ReviewSHA256 ||
		siteplan.Verify(secondSite, firstPlan) == nil {
		t.Fatal("stable template masked a release change")
	}
	before(http.MethodGet, true, http.StatusConflict, "")
	after := probe(second, secondSite, secondPlan)
	after(http.MethodGet, true, http.StatusOK, "second")
	after(http.MethodHead, true, http.StatusOK, "second")
	checked, err := w.Inspect(ctx)
	if err != nil || checked.Current != second.Current || checked.SHA256 != second.SHA256 {
		t.Fatal("preview changed the selected tree")
	}
}
