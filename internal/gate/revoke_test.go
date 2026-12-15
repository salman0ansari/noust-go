// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type viewerClient struct {
	token, csrf, prefix string
	bearer              bool
}

func (v viewerClient) use(r *http.Request) {
	if v.bearer {
		r.Header.Set("Authorization", "Bearer "+v.token)
	} else {
		cookie(v.token)(r)
	}
}

func (v viewerClient) mutate(r *http.Request) {
	v.use(r)
	r.Header.Set(csrfHeader, v.csrf)
}

func issueViewer(t *testing.T, f *fixture, bearer bool) viewerClient {
	t.Helper()
	token, csrf := f.login(t, bearer)
	v := viewerClient{token: token, csrf: csrf, bearer: bearer}
	id, ok := expect(t, f.request("GET", "/api/auth/verify", "", v.use), 200)["session_id"].(string)
	if !ok || len(id) != 32 || !displayedPrefix(id[:12]) {
		t.Fatal("expected opaque public selector")
	}
	v.prefix = id[:12]
	return v
}

func requireRevocation(t *testing.T, w *httptest.ResponseRecorder, status int, want fields, clients ...viewerClient) {
	t.Helper()
	got := expect(t, w, status)
	if want != nil && !reflect.DeepEqual(got, want) {
		t.Fatal("unexpected response schema or values")
	}
	if len(w.Header().Values("Set-Cookie")) != 0 {
		t.Fatal("targeted revocation changed caller cookies")
	}
	for _, c := range clients {
		if strings.Contains(w.Body.String(), c.token) || strings.Contains(w.Body.String(), c.csrf) {
			t.Fatal("revocation response contained a credential")
		}
	}
}

func TestRevokeDisplayedViewerSession(t *testing.T) {
	f := setup(t)
	a, b, c := issueViewer(t, f, false), issueViewer(t, f, true), issueViewer(t, f, false)
	path := "/api/auth/sessions/" + b.prefix
	for _, tc := range []struct {
		path string
		edit func(*http.Request)
		code int
	}{
		{path, nil, 401},
		{path, f.bearer, 400},
		{path, a.use, 403},
		{path, func(r *http.Request) { a.mutate(r); r.Header.Add(csrfHeader, a.csrf) }, 403},
		{path, func(r *http.Request) { a.use(r); r.Header.Set(csrfHeader, b.csrf) }, 403},
		{path, func(r *http.Request) { a.mutate(r); r.Header.Set("Origin", "http://other.test") }, 403},
		{path, func(r *http.Request) { a.mutate(r); r.Header.Set("Authorization", "invalid") }, 401},
		{"/api/auth/sessions/abcdef", a.mutate, 400},
		{"/api/auth/sessions/ABCDEF123456", a.mutate, 400},
		{"/api/auth/sessions/master", a.mutate, 400},
		{"/api/auth/sessions/" + a.prefix, a.mutate, 400},
		{"/api/auth/sessions/revoke-all", a.mutate, 405},
	} {
		requireRevocation(t, f.request("DELETE", tc.path, "", tc.edit), tc.code, nil, a, b, c)
	}
	self := expect(t, f.request("DELETE", sessionsPath+"/"+a.prefix, "", a.mutate), 400)
	if hint, ok := self["hint"].(string); !ok || !strings.Contains(hint, "Sign out") {
		t.Fatal("current-session refusal did not direct the user to Sign out")
	}
	for _, v := range []viewerClient{a, b, c} {
		expect(t, f.request("GET", "/api/apps/test.example.test", "", v.use), 200)
	}
	requireRevocation(t, f.request("DELETE", "/api/v1/auth/sessions/"+b.prefix, "", a.mutate), 200,
		fields{"success": true, "revoked": b.prefix}, a, b, c)
	expect(t, f.request("GET", "/api/apps/test.example.test", "", b.use), 401)
	requireRevocation(t, f.request("DELETE", path, "", a.mutate), 404, nil, a, b, c)
	for _, v := range []viewerClient{a, c} {
		expect(t, f.request("GET", "/api/apps/test.example.test", "", v.use), 200)
	}
}

func TestRevokeOtherViewerSessions(t *testing.T) {
	f := setup(t)
	a, b, c := issueViewer(t, f, true), issueViewer(t, f, false), issueViewer(t, f, true)
	path := "/api/v1/auth/sessions/revoke-others"
	requireRevocation(t, f.request("POST", path, "", f.bearer), 400, nil, a, b, c)
	requireRevocation(t, f.request("POST", path, "", a.use), 403, nil, a, b, c)
	requireRevocation(t, f.request("POST", "/api/auth/sessions/revoke-all", "", a.mutate), 405, nil, a, b, c)
	requireRevocation(t, f.request("POST", path, "", a.mutate), 200,
		fields{"success": true, "message": "Revoked 2 other session(s)"}, a, b, c)
	requireRevocation(t, f.request("POST", path, "", a.mutate), 200,
		fields{"success": true, "message": "Revoked 0 other session(s)"}, a, b, c)
	for _, v := range []viewerClient{b, c} {
		expect(t, f.request("GET", "/api/apps/test.example.test", "", v.use), 401)
	}
	expect(t, f.request("GET", "/api/apps/test.example.test", "", a.use), 200)
	list := expect(t, f.request("GET", sessionsPath, "", a.use), 200)
	if list["active_sessions"] != 1.0 || !strings.HasPrefix(list["current_session"].(string), a.prefix) {
		t.Fatal("caller was removed from its session list")
	}
}

func TestRevocationOnlyMatchesLiveUnambiguousGeneration(t *testing.T) {
	f := setup(t)
	a, b, c, foreign := issueViewer(t, f, false), issueViewer(t, f, false), issueViewer(t, f, false), issueViewer(t, f, false)
	key := func(v viewerClient) digest { return sha256.Sum256([]byte(v.token)) }
	// Artificial collision and foreign generation use only legitimate issued
	// test sessions; no production credential or collision search is needed.
	f.sessions[key(c)].sid = b.prefix + strings.Repeat("e", 20)
	f.sessions[key(foreign)].generation[0] ^= 1
	requireRevocation(t, f.request("DELETE", sessionsPath+"/"+b.prefix, "", a.mutate), 400, nil, a, b, c, foreign)
	requireRevocation(t, f.request("DELETE", sessionsPath+"/"+foreign.prefix, "", a.mutate), 404, nil, a, b, c, foreign)
	if len(f.sessions) != 4 {
		t.Fatal("refusal removed a session")
	}
	f.sessions[key(c)].seen = f.clock.Add(-idle)
	requireRevocation(t, f.request("POST", sessionsPath+"/revoke-others", "", a.mutate), 200,
		fields{"success": true, "message": "Revoked 1 other session(s)"}, a, b, c, foreign)
	if f.sessions[key(c)] == nil || f.sessions[key(foreign)] == nil {
		t.Fatal("revoked an expired or foreign entry")
	}
	requireRevocation(t, f.request("DELETE", sessionsPath+"/"+b.prefix, "", a.mutate), 404, nil, a, b, c, foreign)
}

func TestConcurrentViewerRevocationsFenceStaleCaller(t *testing.T) {
	f := setup(t)
	a, b := issueViewer(t, f, false), issueViewer(t, f, false)
	const path = sessionsPath + "/revoke-others"
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	var outcomes [2]*httptest.ResponseRecorder
	for i, v := range []viewerClient{a, b} {
		go func() {
			defer wg.Done()
			<-start
			outcomes[i] = f.request("POST", path, "", v.mutate)
		}()
	}
	close(start)
	wg.Wait()
	if outcomes[0].Code == 401 {
		a, b = b, a
		outcomes[0], outcomes[1] = outcomes[1], outcomes[0]
	}
	requireRevocation(t, outcomes[0], 200, fields{"success": true, "message": "Revoked 1 other session(s)"}, a, b)
	requireRevocation(t, outcomes[1], 401, nil, a, b)
	expect(t, f.request("GET", "/api/apps/test.example.test", "", a.use), 200)
	expect(t, f.request("GET", "/api/apps/test.example.test", "", b.use), 401)

	fresh := setup(t)
	active, victim := issueViewer(t, fresh, false), issueViewer(t, fresh, false)
	stale := fresh.sessions[sha256.Sum256([]byte(victim.token))].session
	expect(t, fresh.request("DELETE", sessionsPath+"/"+victim.prefix, "", active.mutate), 200)
	r := httptest.NewRequest("POST", "http://127.0.0.1"+path, nil)
	victim.mutate(r)
	w := httptest.NewRecorder()
	harden(w.Header())
	w.Header().Set("X-Noust-Api-Version", "1")
	fresh.revokeSessions(w, r, stale, "", true)
	requireRevocation(t, w, 401, nil, active, victim)
	expect(t, fresh.request("GET", "/api/apps/test.example.test", "", active.use), 200)
}

func TestConcurrentSingleTargetIsRemovedOnce(t *testing.T) {
	f := setup(t)
	a, b, target := issueViewer(t, f, false), issueViewer(t, f, true), issueViewer(t, f, false)
	status := make(chan int, 2)
	start := make(chan struct{})
	for _, v := range []viewerClient{a, b} {
		go func() {
			<-start
			status <- f.request("DELETE", sessionsPath+"/"+target.prefix, "", v.mutate).Code
		}()
	}
	close(start)
	first, second := <-status, <-status
	if min(first, second) != 200 || max(first, second) != 404 {
		t.Fatalf("one target was not removed exactly once: %d, %d", first, second)
	}
	expect(t, f.request("GET", "/api/apps/test.example.test", "", target.use), 401)
	for _, v := range []viewerClient{a, b} {
		expect(t, f.request("GET", "/api/apps/test.example.test", "", v.use), 200)
	}
}
