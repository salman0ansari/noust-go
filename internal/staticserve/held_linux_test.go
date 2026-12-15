// SPDX-License-Identifier: AGPL-3.0-or-later

package staticserve

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type blockedIndexWriter struct {
	*httptest.ResponseRecorder
	started chan struct{}
	resume  chan struct{}
}

func (w blockedIndexWriter) Write(data []byte) (int, error) {
	close(w.started)
	<-w.resume
	return w.ResponseRecorder.Write(data)
}

func TestHeldPreviewHandoffAndInFlight(t *testing.T) {
	f := newFixture(t)
	a := f.publish(t, "first")
	p, err := NewHeld(bg, a, endpoint)
	check(t, err)
	t.Cleanup(func() { _ = p.Close() })
	read := func(body, generation, tree string) {
		t.Helper()
		out := httptest.NewRecorder()
		p.ServeHTTP(out, incoming(t, p.auth, "/"))
		if out.Code != http.StatusOK || out.Body.String() != body ||
			out.Header().Get("X-Noust-Generation") != generation || out.Header().Get("X-Noust-Tree-SHA256") != tree {
			t.Fatal("response did not match one accepted capture")
		}
	}
	move := func(expected uint64, from string, to Approval, accept bool) Generation {
		t.Helper()
		got, changed := p.Handoff(bg, expected, from, to.Current, to.SHA256, to.IndexSHA256)
		if changed != accept {
			t.Fatalf("unexpected acceptance at generation %d", expected)
		}
		return got
	}
	read("first", "0", a.SHA256)

	// Hold one already-authorized response in Write while the owner
	// publishes and accepts B. It must retain A and truthful A headers.
	old := blockedIndexWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	resumed := sync.OnceFunc(func() { close(old.resume) })
	defer resumed()
	request := incoming(t, p.auth, "/")
	done := make(chan struct{})
	go func() { defer close(done); p.ServeHTTP(old, request) }()
	select {
	case <-old.started:
	case <-time.After(3 * time.Second):
		t.Fatal("old response did not reach writer")
	}
	b := f.publish(t, "second")
	read("first", "0", a.SHA256)
	move(1, a.Current, b, false)
	bad := b
	bad.IndexSHA256 = a.IndexSHA256
	move(0, a.Current, bad, false)
	pending := filepath.Join(f.w.Root, ".switch-journal")
	check(t, os.WriteFile(pending, []byte("synthetic pending marker"), 0600))
	move(0, a.Current, b, false)
	check(t, os.Remove(pending))
	read("first", "0", a.SHA256)
	if status := move(0, a.Current, b, true); status.Number != 1 || status.Current != b.Current {
		t.Fatal("B did not advance the accepted generation")
	}
	read("second", "1", b.SHA256)
	resumed()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("old response did not drain")
	}
	if old.Body.String() != "first" || old.Header().Get("X-Noust-Generation") != "0" ||
		old.Header().Get("X-Noust-Tree-SHA256") != a.SHA256 {
		t.Fatal("in-flight response mixed generations")
	}
	_, err = f.w.Rollback(bg, b.Current, a.Current)
	check(t, err)
	read("second", "1", b.SHA256)
	move(1, b.Current, a, true)
	read("first", "2", a.SHA256)

	b = f.publish(t, "second")
	move(0, a.Current, b, false) // same ID as before, but stale generation
	read("first", "2", a.SHA256)
	move(2, a.Current, a, false)
	noAuth := incoming(t, p.auth, "/")
	noAuth.Header.Del("Authorization")
	out := httptest.NewRecorder()
	p.ServeHTTP(out, noAuth)
	if out.Code != http.StatusForbidden || out.Body.Len() != 0 || out.Header().Get("X-Noust-Generation") != "" {
		t.Fatal("unauthenticated request obtained generation or bytes")
	}
}
