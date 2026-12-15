// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func freezeIdentity() PairIdentity {
	return PairIdentity{Generation: strings.Repeat("a", 64), Workspace: strings.Repeat("b", 64), Domain: "freeze.example.test"}
}

func freezeQueue(t *testing.T) (*Queue, string) {
	t.Helper()
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires ordinary owner")
	}
	d, err := os.MkdirTemp("/tmp", "noust-queue-freeze-")
	check(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	root := filepath.Join(d, "ledger")
	q, err := InitFreezePaired(bg, root, testOwner, freezeIdentity())
	check(t, err)
	t.Cleanup(func() { check(t, q.Close()) })
	return q, root
}

func reopenFreeze(t *testing.T, q *Queue, root string) *Queue {
	t.Helper()
	check(t, q.Close())
	got, err := OpenFreezePaired(bg, root, testOwner, freezeIdentity().Domain)
	check(t, err)
	t.Cleanup(func() { check(t, got.Close()) })
	return got
}

func freezeRequest(i int) Request {
	r := request(i, Deploy, "freeze")
	r.ReleaseID += fmt.Sprintf("-%d", i)
	return r
}

func freezePins() SwitchPins {
	return SwitchPins{TargetTree: strings.Repeat("c", 64), TargetIndex: strings.Repeat("d", 64)}
}

func freezeHold(rev int64) PolicyChange {
	return PolicyChange{ExpectedRevision: rev, Action: PolicyHold, Reason: PolicyIncident}
}

func freezeLift(rev int64) PolicyChange {
	return PolicyChange{ExpectedRevision: rev, Action: PolicyLift}
}

func assertFreezeChange(t *testing.T, q *Queue, c PolicyChange) {
	t.Helper()
	got, err := q.ChangeFreeze(bg, c)
	check(t, err)
	expected := PolicyState{Revision: c.ExpectedRevision + 1, Frozen: c.Action == PolicyHold, Reason: c.Reason}
	if got.PolicyState != expected || !got.Changed {
		t.Fatalf("unexpected committed policy %+v", got)
	}
}

func freezeRunning(t *testing.T, q *Queue, i int, epoch int64) (Request, Claim) {
	t.Helper()
	r := freezeRequest(i)
	j, err := q.EnqueueReviewed(bg, r, epoch)
	check(t, err)
	if j.Status != Pending || j.Request != r {
		t.Fatal("wrong admitted job")
	}
	c, err := q.ClaimReviewed(bg, epoch)
	check(t, err)
	if c.Job.Status != Running || c.Job.Request != r {
		t.Fatal("wrong claimed job")
	}
	return r, c
}

func freezeBytes(t *testing.T, root string) []byte {
	t.Helper()
	names, err := os.ReadDir(root)
	check(t, err)
	if len(names) != 2 {
		t.Fatal("unexpected journal or other file in fixture")
	}
	raw, err := os.ReadFile(filepath.Join(root, dbName))
	check(t, err)
	return raw
}

func TestFreezeQueueHoldWinsAndLiftNeverReplays(t *testing.T) {
	q, root := freezeQueue(t)
	req, c := freezeRunning(t, q, 1, 1)
	if _, err := q.ClaimReviewed(bg, 1); err != ErrIdle {
		t.Fatalf("duplicate claim: %v", err)
	}
	pending := freezeRequest(2)
	pending.Type = Update
	_, err := q.EnqueueReviewed(bg, pending, 1)
	check(t, err)
	assertFreezeChange(t, q, freezeHold(1))
	for _, tc := range []struct {
		id   string
		want Status
		flag bool
	}{{pending.ID, Cancelled, false}, {req.ID, Running, true}} {
		j, e := q.Get(bg, tc.id)
		check(t, e)
		if j.Status != tc.want || j.Activating || j.CancelRequested != tc.flag {
			t.Fatalf("wrong hold state: %+v", j)
		}
	}
	before := freezeBytes(t, root)
	if got, e := q.ChangeFreeze(bg, freezeHold(2)); e != nil || got.Changed || !got.Frozen || got.Revision != 2 {
		t.Fatal("repeated hold is not an observation")
	}
	if _, e := q.ChangeFreeze(bg, freezeHold(1)); e != ErrPolicyStale {
		t.Fatalf("stale hold: %v", e)
	}
	conflict := freezeHold(2)
	conflict.Reason = PolicyMaintenance
	if _, e := q.ChangeFreeze(bg, conflict); e != ErrPolicyConflict {
		t.Fatalf("conflicting hold: %v", e)
	}
	if _, e := q.ChangeFreeze(bg, PolicyChange{ExpectedRevision: 2, Action: PolicyHold}); e != ErrInvalid {
		t.Fatal("accepted missing reason")
	}
	if _, e := q.EnqueueReviewed(bg, freezeRequest(3), 1); e != ErrPolicyFrozen {
		t.Fatalf("admitted a held job: %v", e)
	}
	if _, e := q.ClaimReviewed(bg, 1); e != ErrPolicyFrozen {
		t.Fatalf("claimed during hold: %v", e)
	}
	if _, e := q.BeginPairedReviewed(bg, c, req, freezePins(), 1); e != ErrPolicyFrozen {
		t.Fatalf("reserved during hold: %v", e)
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("invalid/no-op observation or refusal changed the database")
	}
	assertFreezeChange(t, q, freezeLift(2))
	if _, e := q.EnqueueReviewed(bg, freezeRequest(3), 1); e != ErrPolicyStale {
		t.Fatalf("accepted stale review after lift: %v", e)
	}
	if _, e := q.ClaimReviewed(bg, 1); e != ErrPolicyStale {
		t.Fatalf("claimed stale review after lift: %v", e)
	}
	for _, epoch := range []int64{1, 3} {
		if _, e := q.BeginPairedReviewed(bg, c, req, freezePins(), epoch); e != ErrPolicyStale {
			t.Fatalf("accepted reserved review %d after lift: %v", epoch, e)
		}
	}
	c.Job = Job{} // a caller's display copy must not influence the terminal result
	j, err := q.Finish(bg, c, Failed)
	check(t, err)
	if j.Status != Cancelled || j.CancelRequested || j.Interrupted || j.FinishedAt == nil {
		t.Fatalf("hold lost to a late failed finish: %+v", j)
	}
	if _, e := q.Finish(bg, c, Failed); e != ErrTransition {
		t.Fatalf("duplicate finish: %v", e)
	}
	q = reopenFreeze(t, q, root)
	if _, e := q.ClaimReviewed(bg, 3); e != ErrIdle {
		t.Fatal("a lift replayed previously queued work")
	}
	if _, e := q.EnqueueReviewed(bg, pending, 3); e != ErrDuplicate {
		t.Fatal("a cancelled job ID was reused")
	}
	pending.ID = "fffffff0"
	if _, e := q.EnqueueReviewed(bg, pending, 3); e != ErrDuplicate {
		t.Fatal("a cancelled stage ID was reused")
	}
	freezeRunning(t, q, 3, 3)
}

func TestFreezeQueueReservationWinsThroughClear(t *testing.T) {
	q, root := freezeQueue(t)
	req, c := freezeRunning(t, q, 1, 1)
	c.Job = Job{}
	slot, err := q.BeginPairedReviewed(bg, c, req, freezePins(), 1)
	check(t, err)
	if slot.Epoch != 1 || slot.Job.Request != req || !slot.Job.Activating {
		t.Fatal("missing persisted epoch or reservation")
	}
	requireBusy := func() {
		t.Helper()
		before := freezeBytes(t, root)
		if got, e := q.ChangeFreeze(bg, freezeHold(1)); e != ErrPolicyBusy || got != (PolicyResult{}) {
			t.Fatalf("changed policy over slot: %+v %v", got, e)
		}
		if _, e := q.EnqueueReviewed(bg, freezeRequest(2), 1); e != ErrPolicyBusy {
			t.Fatal("admission while a slot is unresolved")
		}
		if _, e := q.ClaimReviewed(bg, 1); e != ErrPolicyBusy {
			t.Fatal("claim while a slot is unresolved")
		}
		if !bytes.Equal(before, freezeBytes(t, root)) {
			t.Fatal("busy observation wrote to the queue")
		}
	}
	requireBusy()
	if _, e := q.Finish(bg, c, Completed); e != ErrTransition {
		t.Fatal("settled without verified switch evidence")
	}
	q = reopenFreeze(t, q, root)
	requireBusy()
	found, active, err := q.Attempt(bg)
	check(t, err)
	if !active || slot.Tag != found.Tag || slot.Attempt != found.Attempt {
		t.Fatal("reservation did not survive reopen")
	}
	bad := slot
	bad.Epoch = 3
	if _, e := q.SettlePaired(bg, bad, Completed, false); e != ErrTransition {
		t.Fatal("accepted mismatched epoch evidence")
	}
	j, err := q.SettlePaired(bg, slot, Completed, false)
	check(t, err)
	if j.Status != Completed || j.Activating {
		t.Fatal("incorrect terminal verdict")
	}
	requireBusy()
	q = reopenFreeze(t, q, root)
	requireBusy()
	check(t, q.ClearPaired(bg, slot, Completed))
	assertFreezeChange(t, q, freezeHold(1))
	q = reopenFreeze(t, q, root)
	st, err := q.FreezeStatus(bg)
	check(t, err)
	j, err = q.Get(bg, req.ID)
	check(t, err)
	if !st.Frozen || st.Revision != 2 || j.Status != Completed {
		t.Fatal("post-clear policy or terminal job not persisted")
	}
}

func TestFreezeQueueAbortBeforeCommitIsAtomic(t *testing.T) {
	q, root := freezeQueue(t)
	req, _ := freezeRunning(t, q, 1, 1)
	p := freezeRequest(2)
	_, err := q.EnqueueReviewed(bg, p, 1)
	check(t, err)
	before := freezeBytes(t, root)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	called := false
	got, err := q.changeFreeze(ctx, freezeHold(1), func() { called = true; cancel() })
	if !called || !errors.Is(err, context.Canceled) || got != (PolicyResult{}) {
		t.Fatalf("precommit cancellation: %+v %v", got, err)
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("aborted hold left partial effects")
	}
	q = reopenFreeze(t, q, root)
	s, err := q.FreezeStatus(bg)
	check(t, err)
	j, err := q.Get(bg, req.ID)
	check(t, err)
	w, err := q.Get(bg, p.ID)
	check(t, err)
	if s != (PolicyState{Revision: 1}) || j.Status != Running || j.CancelRequested || w.Status != Pending {
		t.Fatal("policy or queue was partially committed")
	}
}

func TestFreezeQueueOrphansPreserveCancellation(t *testing.T) {
	q, root := freezeQueue(t)
	r, c := freezeRunning(t, q, 1, 1)
	assertFreezeChange(t, q, freezeHold(1))
	assertFreezeChange(t, q, freezeLift(2))
	q = reopenFreeze(t, q, root)
	j, err := q.Get(bg, r.ID)
	check(t, err)
	if j.Status != Running || !j.CancelRequested {
		t.Fatal("implicit recovery modified prebarrier cancellation")
	}
	if _, err = q.Finish(bg, c, Failed); err != ErrTransition {
		t.Fatal("claim from a previous handle accepted")
	}
	check(t, q.PairedOrphans(bg))
	j, err = q.Get(bg, r.ID)
	check(t, err)
	if j.Status != Cancelled || j.Interrupted || j.CancelRequested {
		t.Fatalf("orphaned held job was not cancelled: %+v", j)
	}
	r, _ = freezeRunning(t, q, 2, 3)
	q = reopenFreeze(t, q, root)
	check(t, q.PairedOrphans(bg))
	j, err = q.Get(bg, r.ID)
	check(t, err)
	if j.Status != Failed || !j.Interrupted {
		t.Fatal("an unflagged orphan was not interrupted")
	}
}

func TestFreezeQueueProfileSeparation(t *testing.T) {
	q, root := freezeQueue(t)
	req := freezeRequest(1)
	if _, e := q.Enqueue(bg, req); e != ErrTransition {
		t.Fatal("legacy enqueue crossed profiles")
	}
	if _, e := q.Claim(bg); e != ErrTransition {
		t.Fatal("legacy claim crossed profiles")
	}
	rollback := req
	rollback.Type = Rollback
	if _, e := q.EnqueueReviewed(bg, rollback, 1); e != ErrTransition {
		t.Fatal("unsupported rollback admitted")
	}
	req, c := freezeRunning(t, q, 1, 1)
	if _, e := q.BeginActivation(bg, c); e != ErrTransition {
		t.Fatal("generic reservation accepted")
	}
	if _, e := q.BeginPaired(bg, c, req, freezePins()); e != ErrTransition {
		t.Fatal("v2 reservation accepted")
	}
	if _, e := q.Finish(bg, c, Completed); e != ErrTransition {
		t.Fatal("claimed work succeeded without barrier")
	}
	check(t, q.Close())
	before := freezeBytes(t, root)
	if _, e := OpenPaired(bg, root, testOwner, req.Domain); e != ErrLab {
		t.Fatalf("legacy paired opened NJQ4: %v", e)
	}
	if _, e := Open(bg, root, testOwner); e != ErrLab {
		t.Fatalf("legacy lab opened NJQ4: %v", e)
	}
	if _, e := OpenProtectedIdentity(bg, root, testOwner, req.Domain); e == nil {
		t.Fatal("identity-only opened NJQ4")
	}
	if _, e := openPolicyOnlyLedger(bg, root, testOwner, req.Domain, nil); e == nil {
		t.Fatal("policy-only opened NJQ4")
	}
	if _, e := OpenFreezePaired(bg, root, Owner{99, 98}, req.Domain); e == nil {
		t.Fatal("wrong owner opened NJQ4")
	}
	if _, e := OpenFreezePaired(bg, root, testOwner, "other.example.test"); e == nil {
		t.Fatal("wrong domain opened NJQ4")
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("foreign open changed queue")
	}
	v2 := filepath.Join(filepath.Dir(root), "legacy")
	legacy, err := InitPaired(bg, v2, testOwner, freezeIdentity())
	check(t, err)
	if _, e := legacy.EnqueueReviewed(bg, req, 1); e != ErrTransition {
		t.Fatal("legacy ledger got freeze operation")
	}
	if _, e := legacy.ChangeFreeze(bg, freezeHold(1)); e != ErrTransition {
		t.Fatal("legacy ledger changed policy")
	}
	if _, e := legacy.Enqueue(bg, req); e != nil {
		t.Fatal(e)
	}
	check(t, legacy.Close())
	before = freezeBytes(t, v2)
	if _, e := OpenFreezePaired(bg, v2, testOwner, req.Domain); e == nil {
		t.Fatal("NJQ4 adopted legacy ledger")
	}
	if !bytes.Equal(before, freezeBytes(t, v2)) {
		t.Fatal("foreign open changed legacy queue")
	}
}

func TestFreezeQueueInvalidReviewEvidenceFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, statement string
		settled         bool
	}{
		{"missing-revision", "DELETE FROM job_revisions", false},
		{"orphan-revision", "PRAGMA foreign_keys=OFF; INSERT INTO job_revisions VALUES(99,1)", false},
		{"future-revision", "UPDATE job_revisions SET revision=3", false},
		{"settled-epoch-drift", "UPDATE protected_policy SET revision=3", true},
		{"settled-epoch-missing", `UPDATE switch_attempt SET body=replace(body,',"epoch":1','')`, true},
		{"settled-epoch-mismatch", `UPDATE switch_attempt SET body=replace(body,'"epoch":1','"epoch":3')`, true},
		{"unexpected-catalogue", "CREATE TABLE unexpected (x TEXT) STRICT", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, root := freezeQueue(t)
			req, c := freezeRunning(t, q, 1, 1)
			if tc.settled {
				a, err := q.BeginPairedReviewed(bg, c, req, freezePins(), 1)
				check(t, err)
				_, err = q.SettlePaired(bg, a, Completed, false)
				check(t, err)
			}
			_, err := q.db.ExecContext(bg, tc.statement)
			check(t, err)
			check(t, q.Close())
			before := freezeBytes(t, root)
			if got, e := OpenFreezePaired(bg, root, testOwner, req.Domain); e == nil || got != nil {
				t.Fatal("opened invalid review evidence")
			}
			if !bytes.Equal(before, freezeBytes(t, root)) {
				t.Fatal("bad evidence triggered a write")
			}
		})
	}
}

func TestFreezeQueueManagedAncestorBeforeCreation(t *testing.T) {
	_, root := freezeQueue(t)
	for i, markerName := range []string{".noust-static-job-lab-v2", ".noust-go-static-pair-v2"} {
		ancestor := filepath.Join(filepath.Dir(root), fmt.Sprintf("managed-%d", i))
		nested := filepath.Join(ancestor, "nested")
		check(t, os.MkdirAll(nested, 0700))
		check(t, os.WriteFile(filepath.Join(ancestor, markerName), []byte("reserved"), 0400))
		target := filepath.Join(nested, "queue")
		if q, e := InitFreezePaired(bg, target, testOwner, freezeIdentity()); e != ErrLab || q != nil {
			t.Fatal("accepted managed ancestor")
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatal("managed tree was mutated")
		}
	}
}

func TestFreezeQueueConcurrentBarrierOrHold(t *testing.T) {
	q, _ := freezeQueue(t)
	req, c := freezeRunning(t, q, 1, 1)
	start := make(chan struct{})
	hold := make(chan error, 1)
	barrier := make(chan error, 1)
	go func() { <-start; _, e := q.ChangeFreeze(bg, freezeHold(1)); hold <- e }()
	go func() { <-start; _, e := q.BeginPairedReviewed(bg, c, req, freezePins(), 1); barrier <- e }()
	close(start)
	h, b := <-hold, <-barrier
	_, occupied, err := q.Attempt(bg)
	check(t, err)
	s, err := q.FreezeStatus(bg)
	check(t, err)
	j, err := q.Get(bg, req.ID)
	check(t, err)
	switch {
	case h == nil && b == ErrPolicyFrozen:
		if occupied || !s.Frozen || !j.CancelRequested || j.Activating {
			t.Fatal("hold won but work could activate")
		}
	case h == ErrPolicyBusy && b == nil:
		if !occupied || s.Frozen || j.CancelRequested || !j.Activating {
			t.Fatal("reservation won but hold altered job")
		}
	default:
		t.Fatalf("not exactly one winner: hold=%v reservation=%v", h, b)
	}
}

// An actual SQLite commit refusal must not return a synthetic success or
// cause an automatic retry. Reopen explicitly to discover the outcome.
func TestFreezeQueueCommitRefusalRequiresInspection(t *testing.T) {
	q, root := freezeQueue(t)
	r, c := freezeRunning(t, q, 1, 1)
	pending := freezeRequest(2)
	_, err := q.EnqueueReviewed(bg, pending, 1)
	check(t, err)
	commits := 0
	check(t, q.db.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, db string) int {
			if op == sqlite3.SQLITE_TRANSACTION && a == "COMMIT" {
				commits++
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	result, err := q.ChangeFreeze(bg, freezeHold(1))
	if err != ErrStore || result != (PolicyResult{}) || commits != 1 {
		t.Fatalf("unconfirmed freeze reported or retried: %+v %v (%d)", result, err, commits)
	}
	q = reopenFreeze(t, q, root)
	s, err := q.FreezeStatus(bg)
	check(t, err)
	j, err := q.Get(bg, r.ID)
	check(t, err)
	p, err := q.Get(bg, pending.ID)
	check(t, err)
	if s != (PolicyState{Revision: 1}) || j.Status != Running || j.CancelRequested || p.Status != Pending {
		t.Fatal("commit refusal yielded partial effects")
	}
	if _, e := q.BeginPairedReviewed(bg, c, r, freezePins(), 1); e != ErrTransition {
		t.Fatal("replayed stale approval from a closed handle")
	}
	check(t, q.PairedOrphans(bg))
	for _, id := range []string{r.ID, pending.ID} {
		j, e := q.Get(bg, id)
		check(t, e)
		if j.Status != Failed || !j.Interrupted {
			t.Fatal("unapproved work replayed during explicit recovery")
		}
	}
}

func TestFreezeQueueLegacySlotWireFormat(t *testing.T) {
	_, root := freezeQueue(t)
	legacyRoot := filepath.Join(filepath.Dir(root), "legacy")
	q, err := InitPaired(bg, legacyRoot, testOwner, freezeIdentity())
	check(t, err)
	t.Cleanup(func() { check(t, q.Close()) })
	req := freezeRequest(1)
	_, err = q.Enqueue(bg, req)
	check(t, err)
	c, err := q.Claim(bg)
	check(t, err)
	a, err := q.BeginPaired(bg, c, req, freezePins())
	check(t, err)
	var raw string
	check(t, q.db.QueryRowContext(bg, "SELECT body FROM switch_attempt WHERE id=1").Scan(&raw))
	if strings.Contains(strings.ToLower(raw), "epoch") || a.Epoch != 0 {
		t.Fatal("v2 acquired a protected wire field")
	}
	check(t, q.Close())
	legacy, err := OpenPaired(bg, legacyRoot, testOwner, req.Domain)
	check(t, err)
	t.Cleanup(func() { check(t, legacy.Close()) })
	recovered, active, err := legacy.Attempt(bg)
	check(t, err)
	if !active || recovered.Tag != a.Tag || recovered.Attempt != a.Attempt {
		t.Fatal("legacy reservation changed across reopen")
	}
	_, err = legacy.db.ExecContext(bg, "UPDATE switch_attempt SET body=? WHERE id=1", strings.TrimSuffix(raw, "}")+`,"epoch":1}`)
	check(t, err)
	check(t, legacy.Close())
	before := freezeBytes(t, legacyRoot)
	if got, e := OpenPaired(bg, legacyRoot, testOwner, req.Domain); e == nil || got != nil {
		t.Fatal("v2 accepted a protected epoch")
	}
	if !bytes.Equal(before, freezeBytes(t, legacyRoot)) {
		t.Fatal("invalid foreign slot modified legacy bytes")
	}
}
