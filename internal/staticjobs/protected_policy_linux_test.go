// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
)

func TestProtectedPolicyCompareAndSetIsolation(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	a, b, sameScope, inert := protectedTestFixture(parent, "alpha"), protectedTestFixture(parent, "bravo"),
		protectedTestFixture(parent, "same-scope"), protectedTestFixture(parent, "inert")
	sameScope.Domain = a.Domain
	for _, f := range []Fixture{a, b, sameScope} {
		must(t, InitProtectedPolicy(ctx, f))
	}
	must(t, InitProtected(ctx, inert))
	fixtures := []Fixture{a, b, sameScope, inert}
	snapshot := func() map[string]pairedDiskEntry { return pairedDisk(t, fixtures...) }
	stable := func(before map[string]pairedDiskEntry) {
		t.Helper()
		if !reflect.DeepEqual(before, snapshot()) {
			t.Fatal("read-only observation or refusal changed source bytes, modes, inodes or entries")
		}
	}
	requireState := func(f Fixture, want jobqueue.PolicyState) {
		t.Helper()
		got, err := ProtectedPolicyStatus(ctx, f)
		must(t, err)
		if got != want {
			t.Fatal("wrong policy revision or hold state")
		}
	}
	open := jobqueue.PolicyState{Revision: 1}
	take := jobqueue.PolicyChange{ExpectedRevision: 1, Action: jobqueue.PolicyHold, Reason: jobqueue.PolicyIncident}
	before := snapshot()
	requireState(a, open)
	requireState(b, open)
	requireState(sameScope, open)
	noOp, err := ChangeProtectedPolicy(ctx, a, jobqueue.PolicyChange{ExpectedRevision: 1, Action: jobqueue.PolicyLift})
	must(t, err)
	if noOp != (jobqueue.PolicyResult{PolicyState: open}) {
		t.Fatal("already-open lift is not a revision change")
	}
	for _, bad := range []jobqueue.PolicyChange{
		{ExpectedRevision: 0, Action: jobqueue.PolicyHold, Reason: jobqueue.PolicyIncident},
		{ExpectedRevision: -1, Action: jobqueue.PolicyLift},
		{ExpectedRevision: 1, Action: "hold-until", Reason: jobqueue.PolicyIncident},
		{ExpectedRevision: 1, Action: jobqueue.PolicyHold, Reason: "2031-01-01"},
		{ExpectedRevision: 1, Action: jobqueue.PolicyLift, Reason: jobqueue.PolicyIncident},
		{ExpectedRevision: 1, Action: jobqueue.PolicyHold},
	} {
		if got, err := ChangeProtectedPolicy(ctx, a, bad); err != jobqueue.ErrInvalid || got != (jobqueue.PolicyResult{}) {
			t.Fatal("noncanonical revision/action/reason was not refused")
		}
	}
	wrongPeer, wrongOwner, wrongDomain := a, a, a
	wrongPeer.Workspace = sameScope.Workspace
	wrongOwner.Owner.ProjectID++
	wrongDomain.Domain = b.Domain
	for _, bad := range []Fixture{wrongPeer, wrongOwner, wrongDomain, inert} {
		if got, err := ChangeProtectedPolicy(ctx, bad, take); err == nil || got != (jobqueue.PolicyResult{}) {
			t.Fatal("foreign peer or inert profile was accepted")
		}
		if _, err := ProtectedPolicyStatus(ctx, bad); err == nil {
			t.Fatal("foreign identity produced policy state")
		}
	}
	if err := InitProtectedPolicy(ctx, inert); err == nil {
		t.Fatal("attempted to adopt an inert root")
	}
	if _, err := ValidateProtected(ctx, a); err == nil {
		t.Fatal("identity-only reader admitted policy-only root")
	}
	if s, err := OpenPairedClean(ctx, a); err == nil {
		_ = s.Close()
		t.Fatal("legacy job session admitted policy-only fixtures")
	}
	stable(before)
	guard := func(want map[string]pairedDiskEntry) {
		t.Helper()
		after := snapshot()
		if len(after) != len(want) {
			t.Fatal("policy update added or removed a fixture entry")
		}
		for k, v := range after {
			if k == a.Ledger+"/static-jobs.sqlite3" {
				if prev, ok := want[k]; !ok || v.mode != prev.mode || v.dev != prev.dev || v.inode != prev.inode || v.bytes == prev.bytes {
					t.Fatal("mutation replaced or repermissioned the ledger")
				}
				continue
			}
			if got, ok := want[k]; !ok || v != got {
				t.Fatal("mutation changed its peer, mode or an unrelated app")
			}
		}
	}
	held := jobqueue.PolicyState{Revision: 2, Frozen: true, Reason: jobqueue.PolicyIncident}
	result, err := ChangeProtectedPolicy(ctx, a, take)
	must(t, err)
	if result != (jobqueue.PolicyResult{PolicyState: held, Changed: true}) {
		t.Fatal("hold did not commit exactly one revision")
	}
	requireState(a, held)
	requireState(b, open)
	requireState(sameScope, open)
	guard(before)
	before = snapshot()
	if got, err := ChangeProtectedPolicy(ctx, a, take); !errors.Is(err, jobqueue.ErrPolicyStale) || got != (jobqueue.PolicyResult{}) {
		t.Fatal("stale matching hold did not produce an empty conflict")
	}
	take.ExpectedRevision = 2
	noOp, err = ChangeProtectedPolicy(ctx, a, take)
	must(t, err)
	if noOp != (jobqueue.PolicyResult{PolicyState: held}) {
		t.Fatal("same-revision repeated hold changed the policy")
	}
	take.Reason = jobqueue.PolicyMaintenance
	if got, err := ChangeProtectedPolicy(ctx, a, take); !errors.Is(err, jobqueue.ErrPolicyConflict) || got != (jobqueue.PolicyResult{}) {
		t.Fatal("in-place replacement of a hold reason was allowed")
	}
	stable(before)
	reopened := jobqueue.PolicyState{Revision: 3}
	result, err = ChangeProtectedPolicy(ctx, a, jobqueue.PolicyChange{ExpectedRevision: 2, Action: jobqueue.PolicyLift})
	must(t, err)
	if result != (jobqueue.PolicyResult{PolicyState: reopened, Changed: true}) {
		t.Fatal("lift did not commit exactly one revision")
	}
	requireState(a, reopened)
	requireState(b, open)
	guard(before)
}

func TestProtectedPolicyCannotCreateUnderManagedOrInvalidParent(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	old := protectedTestFixture(parent, "old")
	must(t, InitPaired(ctx, old))
	before := pairedDisk(t, old)
	for _, bad := range []Fixture{protectedTestFixture(old.Ledger, "inside"), protectedTestFixture(old.Workspace.Root, "within")} {
		if err := InitProtectedPolicy(ctx, bad); err == nil {
			t.Fatal("protected policy initialized beneath an old managed root")
		}
		if _, err := os.Lstat(bad.Workspace.Root); !os.IsNotExist(err) {
			t.Fatal("parent refusal left a partial root")
		}
	}
	if !reflect.DeepEqual(before, pairedDisk(t, old)) {
		t.Fatal("managed-parent rejection changed an existing pair")
	}
	bad := protectedTestFixture(parent, "wrong")
	bad.Ledger = parent + "/" + strings.Repeat("a", 256)
	if err := InitProtectedPolicy(ctx, bad); err == nil {
		t.Fatal("invalid second prospective target was accepted")
	}
	if _, err := os.Lstat(bad.Workspace.Root); !os.IsNotExist(err) {
		t.Fatal("invalid prospective target wrote its workspace peer")
	}
}
