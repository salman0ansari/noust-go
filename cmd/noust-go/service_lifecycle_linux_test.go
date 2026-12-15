// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo && (amd64 || arm64)

package main

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
	sc "github.com/salman0ansari/noust-go/internal/servicecontrol"
)

// Test fixture only: reload the pinned role graph at both boundaries. The
// target, not a name in an inventory report, binds the simulated activity.
// Neither an incoming account number nor an arbitrary snapshot is accepted
// from a caller. This is not a way to authenticate or operate a service.
func lifecycleDecision(ctx context.Context, q accesssnapshot.Request, action sc.Action, seq, gen uint64) sc.Decision {
	d := sc.Decision{
		Target: sc.Target{TeamID: q.TeamID, ProjectID: q.ProjectID, EnvironmentID: q.EnvironmentID,
			AppID: q.AppID, ServiceID: q.ServiceID, Domain: q.Domain},
		ActorID: q.AccountID, Sequence: seq, Generation: gen, Action: action,
	}
	if q.Kind != accesssnapshot.Service {
		return d
	}
	var need accessgo.Permission
	switch action {
	case sc.Inspect:
		need, d.Capability = accessgo.ServerRead, sc.ServerRead
	case sc.Start, sc.Restart, sc.Stop, sc.Enable, sc.Disable:
		need, d.Capability = accessgo.AppsOperate, sc.AppsOperate
	default:
		return d
	}
	s, err := accesssnapshot.Load(ctx, q)
	d.Granted = err == nil && s.Can(q, need)
	return d
}

func TestServiceLifecycleLab(t *testing.T) {
	ctx := context.Background()
	// Closed, checked-in synthetic fixture for a non-static app. It is
	// isolated from both the CLI's recorded inventory and actual accounts.
	op := recoveryPolicyFixture(t, t.TempDir())
	op.Kind, op.AppID, op.Domain = accesssnapshot.Service, 1002, "worker.example.test"
	op.ServiceID, op.ServiceName = 2002, "worker.service"
	viewer := op
	viewer.AccountID = 101
	first := lifecycleDecision(ctx, op, sc.Restart, 1, 1)
	if !first.Granted || !lifecycleDecision(ctx, viewer, sc.Inspect, 1, 1).Granted {
		t.Fatal("missing synthetic operator or observer")
	}
	target := first.Target
	record := sc.Record{Present: true, Status: sc.Inactive, Baseline: true, Pending: sc.Environment | sc.Limits | sc.Build | sc.Health}
	c, err := sc.New(target, 1, record)
	if err != nil {
		t.Fatal(err)
	}

	disabled, wrongName, peer, other := op, op, op, op
	disabled.AccountID = 103
	wrongName.ServiceName = "next.service"
	peer.EnvironmentID, peer.AppID, peer.Domain = 112, 1004, "next.example.test"
	peer.ServiceID, peer.ServiceName = 2004, "next.service"
	other.AccountID, other.TeamID, other.ProjectID, other.EnvironmentID = 105, 2, 21, 211
	other.AppID, other.Domain, other.ServiceID, other.ServiceName = 1003, "other.example.test", 2003, "other.service"
	for _, q := range []accesssnapshot.Request{viewer, disabled, wrongName, peer, other} {
		d := lifecycleDecision(ctx, q, sc.Restart, 1, 1)
		if d.Granted != (q == other) {
			t.Fatal("unexpected role decision for service scope")
		}
		if _, err := c.Prepare(ctx, d); err != sc.ErrDenied {
			t.Fatal("scope escaped into another service")
		}
	}
	ticket, err := c.Prepare(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	unverified := op
	unverified.SHA256[0] ^= 1
	stale := lifecycleDecision(ctx, unverified, sc.Restart, 1, 1)
	if r, err := c.Resolve(ctx, ticket, stale, sc.Script{Target: target, Generation: 1, Ownership: sc.Owned}); err != sc.ErrDenied || len(r.Trace) != 0 {
		t.Fatal("stale policy reached a simulated action")
	}
	if _, err := c.Resolve(ctx, ticket, first, sc.Script{}); err != sc.ErrTicket {
		t.Fatal("ticket reused after denial")
	}
	if _, err := c.Prepare(ctx, first); err != sc.ErrStale {
		t.Fatal("decision replayed after denial")
	}

	step := func(q accesssnapshot.Request, action sc.Action, seq, gen uint64, s sc.Script, want error) sc.Result {
		t.Helper()
		d := lifecycleDecision(ctx, q, action, seq, gen)
		reservation, err := c.Prepare(ctx, d)
		if err != nil {
			t.Fatalf("sequence %d: %v", seq, err)
		}
		s.Target, s.Generation, s.Ownership = target, gen, sc.Owned
		fresh := lifecycleDecision(ctx, q, action, seq, gen)
		got, err := c.Resolve(ctx, reservation, fresh, s)
		if err != want {
			t.Fatalf("sequence %d: %v, want %v", seq, err, want)
		}
		return got
	}
	// Python records a boot flag after a negative reply. That metadata is
	// neither proof of success nor an observation.
	refused := step(op, sc.Enable, 2, 1, sc.Script{ActionReply: sc.Negative}, sc.ErrNegative)
	if refused.Outcome != sc.Refused || !refused.Record.Enabled || refused.Generation != 2 ||
		!slices.Equal(refused.Trace, []sc.Step{sc.CheckOwnership, sc.RequestAction, sc.LookupBootRecord, sc.RecordBoot}) {
		t.Fatal("negative boot action or metadata order changed")
	}
	observed := sc.Script{Probes: sc.Probes{Activity: sc.Active, Boot: sc.Disabled, Details: sc.Accepted,
		Properties: sc.Properties{State: sc.Active, Phase: sc.Running}}}
	read := step(viewer, sc.Inspect, 3, 2, observed, nil)
	if !read.Status.Complete || !read.Status.Active || read.Status.Enabled || read.Record != refused.Record {
		t.Fatal("stored flags substituted for observation")
	}
	restart := sc.Script{Gate: sc.Accepted, Clear: sc.Accepted, ActionReply: sc.Lost}
	lost := step(op, sc.Restart, 4, 2, restart, sc.ErrUncertain)
	if lost.Outcome != sc.Uncertain || !lost.RequiresInspection || lost.Generation != 3 || lost.Record != refused.Record {
		t.Fatal("lost reply treated as a mutation verdict")
	}
	blocked := func(seq uint64) {
		t.Helper()
		if _, err := c.Prepare(ctx, lifecycleDecision(ctx, op, sc.Start, seq, 3)); err != sc.ErrInspect {
			t.Fatal("another action admitted with incomplete evidence")
		}
	}
	blocked(5)
	partial := observed
	partial.Probes.Details = sc.Negative
	incomplete := step(viewer, sc.Inspect, 6, 3, partial, nil)
	if !incomplete.RequiresInspection || incomplete.Status.Complete || !incomplete.Status.Active {
		t.Fatal("partial evidence cleared uncertainty")
	}
	blocked(7)
	old := lifecycleDecision(ctx, op, sc.Restart, 9, 3)
	full := step(viewer, sc.Inspect, 8, 3, observed, nil)
	if full.RequiresInspection || !full.Status.Complete || full.Generation != 4 ||
		!slices.Equal(full.Trace, []sc.Step{sc.CheckOwnership, sc.ReadActivity, sc.ReadBoot, sc.ReadDetails, sc.ReadSchedule}) {
		t.Fatal("inspection did not recover conservatively")
	}
	if _, err := c.Prepare(ctx, old); err != sc.ErrStale {
		t.Fatal("pre-recovery decision replayed")
	}
	restart.Clear, restart.ActionReply = sc.Negative, sc.Accepted
	ok := step(op, sc.Restart, 10, 4, restart, nil)
	if ok.Outcome != sc.Confirmed || !ok.ClearRejected || ok.Record.Status != sc.Active ||
		ok.Generation != 5 || ok.Record.Pending != sc.Build|sc.Health || ok.Status != (sc.Status{}) {
		t.Fatal("wrong restart baseline or inferred live state")
	}
	stop := step(op, sc.Stop, 11, 5, sc.Script{ActionReply: sc.Negative}, sc.ErrNegative)
	if stop.Outcome != sc.Refused || stop.Record.Status != sc.Inactive || stop.Generation != 6 {
		t.Fatal("negative stop reported as success")
	}
	final := step(viewer, sc.Inspect, 12, 6, observed, nil)
	if final.Record != stop.Record || !final.Status.Active || final.Status.Enabled {
		t.Fatal("replaced observation with stale record")
	}
	b, err := os.ReadFile(filepath.Join(op.Root, accesssnapshot.Filename))
	if err != nil || sha256.Sum256(b) != op.SHA256 {
		t.Fatal("changed the policy fixture")
	}
	if entries, err := os.ReadDir(op.Root); err != nil || len(entries) != 1 {
		t.Fatal("created unexpected files")
	}
	t.Log("Verified scoped denial, negative bookkeeping, unknown response, observation barrier and fresh restart on an unchanged synthetic policy graph.")
}
