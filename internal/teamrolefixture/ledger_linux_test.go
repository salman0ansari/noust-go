// SPDX-License-Identifier: AGPL-3.0-or-later

package teamrolefixture

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

var ctx = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func lab(t *testing.T) (string, Revision) {
	t.Helper()
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires ordinary ownership of a disposable roster")
	}
	p, err := os.MkdirTemp("/tmp", "noust-team-role-test-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(p) })
	root := filepath.Join(p, "noust-team-role-fixture-test")
	r, err := Init(ctx, root)
	must(t, err)
	return root, r
}

func accepted(t *testing.T, root string, r Revision, c Change) (Decision, Revision) {
	t.Helper()
	p, err := Plan(ctx, root, r.SHA256, c)
	must(t, err)
	if !p.Allowed || p.Next == nil {
		t.Fatalf("expected current role decision: %+v", p)
	}
	a, err := Apply(ctx, root, r.SHA256, p.SHA256, c)
	must(t, err)
	if a.Revision != *p.Next || !reflect.DeepEqual(a.Decision, p) {
		t.Fatal("applied evidence does not match independently pinned plan")
	}
	return p, a.Revision
}

func TestRoleWorkflowRevokesOnlyTheExactScope(t *testing.T) {
	root, old := lab(t)
	c := Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: "operator"}
	start, err := Inspect(ctx, root, old.SHA256, 2, 1)
	must(t, err)
	if start.Access.AppDeploy || start.Access.TeamRole != "viewer" {
		t.Fatal("initial fixture unexpectedly grants deploy")
	}
	p, err := Plan(ctx, root, old.SHA256, c)
	must(t, err)
	if !p.Allowed || !p.Changed || p.Next == nil || p.Next.Generation != old.Generation+1 ||
		!p.After.AppDeploy || p.After.MachineAdmin || p.After.FleetAdmin || p.After.TeamManage {
		t.Fatal("scoped membership change did not predict the exact limited additional access")
	}
	if _, err := Inspect(ctx, root, p.Next.SHA256, 2, 1); !errors.Is(err, ErrRevision) {
		t.Fatal("a forecast was accepted before publication")
	}
	mismatch := c
	mismatch.Role = "admin"
	if _, err := Apply(ctx, root, old.SHA256, p.SHA256, mismatch); !errors.Is(err, ErrReview) {
		t.Fatal("operator review was used for a different requested role")
	}

	// Model a lost success response: retain only the prediction already
	// held independently before the write. No retry or pointer guessing.
	_, err = Apply(ctx, root, old.SHA256, p.SHA256, c)
	must(t, err)
	post, err := Inspect(ctx, root, p.Next.SHA256, 2, 1)
	must(t, err)
	if post.Access != *p.After {
		t.Fatal("read-only evidence diverges from the independently reviewed result")
	}
	if _, err := Inspect(ctx, root, old.SHA256, 2, 1); !errors.Is(err, ErrRevision) {
		t.Fatal("old authorization generation was readmitted")
	}
	foreign, err := Inspect(ctx, root, p.Next.SHA256, 2, 2)
	must(t, err)
	if foreign.Access.TeamRead || foreign.Access.AppDeploy {
		t.Fatal("grant escaped the selected team")
	}
	noChanged, err := Plan(ctx, root, p.Next.SHA256, c)
	must(t, err)
	if !noChanged.Allowed || noChanged.Changed || noChanged.Next == nil || *noChanged.Next != *p.Next {
		t.Fatal("idempotent request would perform a write")
	}
	fi, err := os.Stat(filepath.Join(root, state))
	must(t, err)
	noop, err := Apply(ctx, root, p.Next.SHA256, noChanged.SHA256, c)
	must(t, err)
	afterNoop, err := os.Stat(filepath.Join(root, state))
	must(t, err)
	if noop.Revision != *p.Next || !os.SameFile(fi, afterNoop) || !fi.ModTime().Equal(afterNoop.ModTime()) {
		t.Fatal("already effective membership wrote a new roster image")
	}

	remove := c
	remove.Operation, remove.Role = Remove, ""
	r, next := accepted(t, root, *p.Next, remove)
	if r.After.AppDeploy || r.After.TeamRead || r.After.ActiveTeam != 0 {
		t.Fatal("removal retained the revoked membership or its active-team choice")
	}
	after, err := Inspect(ctx, root, next.SHA256, 2, 1)
	must(t, err)
	if after.Access.AppDeploy || after.Access.TeamRole != "" {
		t.Fatal("revoked permission returned after reopening the roster")
	}
	if _, err := Apply(ctx, root, p.Next.SHA256, p.SHA256, c); !errors.Is(err, ErrRevision) {
		t.Fatal("retired authorization was replayed")
	}
}

func TestConcurrentOwnersCannotBothLeave(t *testing.T) {
	root, old := lab(t)
	_, now := accepted(t, root, old, Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: "owner"})
	first := Change{Actor: 1, Team: 1, Account: 1, Operation: Remove}
	next := Change{Actor: 2, Team: 1, Account: 2, Operation: Remove}
	p1, err := Plan(ctx, root, now.SHA256, first)
	must(t, err)
	p2, err := Plan(ctx, root, now.SHA256, next)
	must(t, err)
	if !p1.Allowed || !p2.Allowed || *p1.Next == *p2.Next {
		t.Fatal("competing admissible changes did not have separate exact reviews")
	}
	type result struct {
		who int64
		a   Applied
		err error
	}
	out := make(chan result, 2)
	var wg sync.WaitGroup
	for _, p := range []Decision{p1, p2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, e := Apply(ctx, root, now.SHA256, p.SHA256, p.Request)
			out <- result{p.Request.Actor, a, e}
		}()
	}
	wg.Wait()
	close(out)
	var winning result
	count := 0
	for r := range out {
		if r.err == nil {
			winning = r
			count++
		} else if !errors.Is(r.err, ErrRevision) && !errors.Is(r.err, ErrFixture) {
			t.Fatal(r.err)
		}
	}
	remaining := int64(3) - winning.who
	if count != 1 {
		t.Fatalf("expected one revision winner, got %d", count)
	}
	self := Change{Actor: remaining, Team: 1, Account: remaining, Operation: Remove}
	p, err := Plan(ctx, root, winning.a.Revision.SHA256, self)
	must(t, err)
	if p.Allowed || p.Reason != "last_usable_team_owner" || p.Next != nil {
		t.Fatal("disabled owner was counted as a surviving managing principal")
	}
	if _, err := Apply(ctx, root, winning.a.Revision.SHA256, p.SHA256, self); !errors.Is(err, ErrDenied) {
		t.Fatal("owner revocation escaped the transaction scope")
	}
}

func TestRosterHistoryCapAndUnpublishedImageFailClosed(t *testing.T) {
	root, rev := lab(t)
	for n := 0; n < maxChanges; n++ {
		role := "operator"
		if n%2 != 0 {
			role = "viewer"
		}
		_, rev = accepted(t, root, rev, Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: role})
	}
	next := Change{Actor: 1, Team: 1, Account: 2, Operation: Set, Role: "operator"}
	p, err := Plan(ctx, root, rev.SHA256, next)
	must(t, err)
	if p.Allowed || p.Changed || p.Reason != "fixture_history_full" || p.Next != nil {
		t.Fatal("the plan promised an uncommittable change at capacity")
	}
	next.Role = "viewer"
	_, same := accepted(t, root, rev, next)
	if same != rev {
		t.Fatal("no-op at capacity advanced the revision")
	}

	// An interrupted, uncommitted synthetic writer leaves an intent. No
	// request may assume the previously published role is still current.
	must(t, os.WriteFile(filepath.Join(root, pending), []byte("synthetic pending image"), 0600))
	if _, err := Inspect(ctx, root, rev.SHA256, 2, 1); !errors.Is(err, ErrFixture) {
		t.Fatal("an uncertain fixture fell back to a previous grant")
	}
}

func TestMovedFixtureAndInconsistentRoleHistoryRefused(t *testing.T) {
	root, rev := lab(t)
	moved := root + "-moved"
	must(t, os.Rename(root, moved))
	if _, err := Inspect(ctx, moved, rev.SHA256, 1, 1); !errors.Is(err, ErrFixture) {
		t.Fatal("receipts transferred to another fixture spelling")
	}
	must(t, os.Rename(moved, root))
	f := filepath.Join(root, state)
	invalid := ledgerImage{Schema: Schema, Generation: 2, Events: []Change{
		{Actor: 2, Team: 2, Account: 9, Operation: Upsert, Role: "admin"},
	}}
	must(t, os.WriteFile(f, canonical(invalid), 0600))
	if _, err := Inspect(ctx, root, strings.Repeat("a", 64), 9, 2); !errors.Is(err, ErrFixture) {
		t.Fatal("canonical but unauthorized history was not rejected")
	}
}
