// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
)

func policyOnlyFixture(t *testing.T) (string, Owner, string, release.PrivateWorkspace) {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("policy-only fixture requires an ordinary owner")
	}
	parent, err := os.MkdirTemp("/tmp", "noust-policy-only-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	w := release.PrivateWorkspace{Root: filepath.Join(parent, "workspace")}
	root := filepath.Join(parent, "ledger")
	owner := Owner{ProjectID: 7, EnvironmentID: 9}
	domain := "protected.example.test"
	p := release.Pair{Generation: strings.Repeat("a", 64), Scope: ProtectedPolicyScope(owner, domain)}
	workspace, err := w.SeedProtectedPolicyPair(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	p, err = InitProtectedPolicyIdentity(context.Background(), root, owner,
		PairIdentity{Generation: p.Generation, Workspace: workspace, Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SealProtectedPolicyPair(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return root, owner, domain, w
}

func TestPolicyOnlyRollbackBeforeCommitAndHeldLease(t *testing.T) {
	root, owner, domain, w := policyOnlyFixture(t)
	path := filepath.Join(root, dbName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fst, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	bg := context.Background()
	request := PolicyChange{ExpectedRevision: 1, Action: PolicyHold, Reason: PolicyIncident}
	l, err := openPolicyOnlyLedger(bg, root, owner, domain, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, busy := ChangeProtectedPolicy(bg, root, owner, domain, w, request)
	if err := l.dir.Close(); err != nil {
		t.Fatal(err)
	}
	if busy != ErrLocked || got != (PolicyResult{}) {
		t.Fatal("held ledger did not refuse an independent writer")
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	reached := false
	got, err = changeProtectedPolicy(ctx, root, owner, domain, w, request, func() {
		reached = true
		cancel()
	})
	if !reached || !errors.Is(err, context.Canceled) || got != (PolicyResult{}) {
		t.Fatal("pre-commit cancellation did not roll back the typed update")
	}
	s, err := ProtectedPolicyStatus(bg, root, owner, domain, w)
	if err != nil || s != (PolicyState{Revision: 1}) {
		t.Fatal("cancelled hold altered the persisted observation")
	}
	after, e1 := os.ReadFile(path)
	now, e2 := os.Stat(path)
	names, e3 := os.ReadDir(root)
	if e1 != nil || e2 != nil || e3 != nil || !bytes.Equal(before, after) || !os.SameFile(fst, now) ||
		fst.Mode() != now.Mode() || len(names) != 2 {
		t.Fatal("cancelled mutation replaced bytes or left a journal")
	}
}

func TestPolicyOnlyCompetingSameRevision(t *testing.T) {
	root, owner, domain, w := policyOnlyFixture(t)
	ctx := context.Background()
	type outcome struct {
		result PolicyResult
		err    error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, reason := range []PolicyReason{PolicyIncident, PolicyMaintenance} {
		go func(r PolicyReason) {
			<-start
			v, err := ChangeProtectedPolicy(ctx, root, owner, domain, w, PolicyChange{ExpectedRevision: 1, Action: PolicyHold, Reason: r})
			results <- outcome{v, err}
		}(reason)
	}
	close(start)
	var seen, refused int
	var committed PolicyState
	for i := 0; i < 2; i++ {
		r := <-results
		switch r.err {
		case nil:
			if !r.result.Changed || !r.result.Frozen || r.result.Revision != 2 {
				t.Fatal("competing result was not a single hold")
			}
			seen++
			committed = r.result.PolicyState
		case ErrLocked, ErrPolicyStale:
			if r.result != (PolicyResult{}) {
				t.Fatal("refused competitor returned unconfirmed state")
			}
			refused++
		default:
			t.Fatalf("unexpected competing CAS result: %v", r.err)
		}
	}
	if seen != 1 || refused != 1 {
		t.Fatal("both writers were not serialized")
	}
	s, err := ProtectedPolicyStatus(ctx, root, owner, domain, w)
	if err != nil || s != committed {
		t.Fatal("one committed result does not match persisted policy")
	}
}

func TestPolicyOnlyExhaustionNeverStrandsHold(t *testing.T) {
	open := PolicyState{Revision: math.MaxInt64 - 2}
	held, err := policyOnlyTransition(open, PolicyChange{ExpectedRevision: open.Revision, Action: PolicyHold, Reason: PolicyMaintenance})
	if err != nil || !held.Changed || !held.Frozen || held.Revision != math.MaxInt64-1 {
		t.Fatal("last available hold did not reserve its lift")
	}
	lifted, err := policyOnlyTransition(held.PolicyState, PolicyChange{ExpectedRevision: held.Revision, Action: PolicyLift})
	if err != nil || !lifted.Changed || lifted.Frozen || lifted.Revision != math.MaxInt64 || lifted.Reason != "" {
		t.Fatal("last possible hold could not be lifted")
	}
	if next, err := policyOnlyTransition(lifted.PolicyState, PolicyChange{ExpectedRevision: lifted.Revision, Action: PolicyHold, Reason: PolicyIncident}); err != ErrPolicyExhausted || next != (PolicyResult{}) {
		t.Fatal("exhausted policy attempted rollover")
	}
}
