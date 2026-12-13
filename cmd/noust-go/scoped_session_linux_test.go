// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo && (amd64 || arm64)

package main

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
	ss "github.com/salman0ansari/noust-go/internal/scopesession"
	sc "github.com/salman0ansari/noust-go/internal/servicecontrol"
)

// Synthetic, process-local only. This integration deliberately offers no
// way for a CLI, viewer, stored unit name or network request to supply an
// identity, a binding or a session. The controller consumes inert replies.
func TestScopedSessionLab(t *testing.T) {
	ctx := context.Background()
	q := recoveryPolicyFixture(t, t.TempDir())
	q.Kind, q.AppID, q.Domain = accesssnapshot.Service, 1002, "worker.example.test"
	q.ServiceID, q.ServiceName = 2002, "worker.service"
	binding := ss.Binding{Request: q, Permission: accessgo.AppsOperate}
	limits := ss.Limits{Window: time.Hour, Idle: 30 * time.Minute, Absolute: 2 * time.Hour, Capacity: 2}
	newStore := func(b ss.Binding) *ss.Store {
		t.Helper()
		s, err := ss.New(b, limits)
		if err != nil {
			t.Fatal("scope setup failed")
		}
		return s
	}
	viewer, disabled, peer, changed := binding, binding, binding, binding
	viewer.Request.AccountID = 101
	disabled.Request.AccountID = 103
	peer.Request.EnvironmentID, peer.Request.AppID, peer.Request.Domain = 112, 1004, "next.example.test"
	peer.Request.ServiceID, peer.Request.ServiceName = 2004, "next.service"
	changed.Request.SHA256[0] ^= 1
	for _, bad := range []ss.Binding{viewer, disabled, peer, changed} {
		if _, err := newStore(bad).Issue(ctx); err != ss.ErrDenied {
			t.Fatal("unauthorized session issued")
		}
	}
	s := newStore(binding)
	first, err := s.Issue(ctx)
	if err != nil {
		t.Fatal("operator session unavailable")
	}
	second, err := s.Issue(ctx)
	if err != nil {
		t.Fatal("second family unavailable")
	}
	if _, err := s.Issue(ctx); err != ss.ErrDenied {
		t.Fatal("over capacity")
	}
	viewer.Permission = accessgo.AppsRead
	readers := newStore(viewer)
	read, err := readers.Issue(ctx)
	if err != nil || readers.Use(ctx, read, viewer) != nil {
		t.Fatal("authorized observation refused")
	}
	for _, bad := range []ss.Binding{viewer, disabled, peer, changed} {
		if s.Use(ctx, first, bad) != ss.ErrDenied {
			t.Fatal("decision escaped its exact binding")
		}
	}
	if s.Use(ctx, read, binding) != ss.ErrDenied || newStore(binding).Use(ctx, first, binding) != ss.ErrDenied {
		t.Fatal("session accepted by a different store")
	}

	// The synthetic role graph and the scoped session must each pass
	// separately on both sides of a reservation. A session is not authority.
	decision := func(token ss.Token, seq uint64) sc.Decision {
		d := lifecycleDecision(ctx, q, sc.Enable, seq, 1)
		d.Granted = d.Granted && s.Use(ctx, token, binding) == nil
		return d
	}
	start := decision(first, 1)
	controller, err := sc.New(start.Target, 1, sc.Record{Present: true, Status: sc.Inactive})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := controller.Prepare(ctx, start)
	if err != nil {
		t.Fatal("reservation refused")
	}
	alias := *s
	alias.Revoke(first)
	answers := sc.Script{Target: start.Target, Generation: 1, Ownership: sc.Owned, ActionReply: sc.Accepted}
	if result, err := controller.Resolve(ctx, ticket, decision(first, 1), answers); err != sc.ErrDenied || len(result.Trace) != 0 {
		t.Fatal("revoked family crossed the recheck")
	}
	if _, err := controller.Resolve(ctx, ticket, start, answers); err != sc.ErrTicket {
		t.Fatal("decision replayed")
	}
	if _, err := controller.Prepare(ctx, decision(read, 2)); err != sc.ErrDenied {
		t.Fatal("observer promoted")
	}
	ticket, err = controller.Prepare(ctx, decision(second, 2))
	if err != nil {
		t.Fatal("unrelated family revoked")
	}
	done, err := controller.Resolve(ctx, ticket, decision(second, 2), answers)
	if err != nil || done.Outcome != sc.Confirmed || !done.Record.Enabled {
		t.Fatal("fresh synthetic approval refused")
	}

	// Calls that overlap revocation can finish on either side. No call
	// that starts after RevokeAll returns may succeed, even via a copy.
	third, err := s.Issue(ctx)
	if err != nil {
		t.Fatal("revoked family did not release capacity")
	}
	var wg sync.WaitGroup
	begin := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			if err := alias.Use(ctx, third, binding); err != nil && err != ss.ErrDenied {
				t.Error("unexpected concurrent result")
			}
		}()
	}
	close(begin)
	s.RevokeAll()
	wg.Wait()
	for _, token := range []ss.Token{first, second, third} {
		if alias.Use(ctx, token, binding) != ss.ErrDenied {
			t.Fatal("revoked family restored")
		}
	}
	if readers.Use(ctx, read, viewer) != nil {
		t.Fatal("one store's revocation affected another binding")
	}
	readers.RevokeAll()
	data, err := os.ReadFile(filepath.Join(q.Root, accesssnapshot.Filename))
	if err != nil || sha256.Sum256(data) != q.SHA256 {
		t.Fatal("fixture changed")
	}
	if files, err := os.ReadDir(q.Root); err != nil || len(files) != 1 {
		t.Fatal("unexpected state files")
	}
	t.Log("Verified bound synthetic sessions, mid-reservation revocation, independent families, concurrent checks and unchanged role fixture.")
}
