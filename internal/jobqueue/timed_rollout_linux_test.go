// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

func TestTimedPauseResumeAndIsolation(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedWindow(), &now)
	r, c := timedRun(t, q)
	pending := freezeRequest(2)
	timedSubmit(t, q, pending, 1)
	review, e := q.ReviewTimed(bg, freezeRequest(3), 1)
	check(t, e)
	got, e := q.ChangeTimedRollout(bg, 1, RolloutPaused)
	check(t, e)
	if got != (RolloutResult{Revision: 3, Rollout: RolloutPaused, Changed: true}) {
		t.Fatalf("wrong pause: %+v", got)
	}
	before := freezeBytes(t, root)
	if _, e = q.ChangeTimedRollout(bg, 1, RolloutEnabled); e != ErrPolicyStale {
		t.Fatalf("stale resume: %v", e)
	}
	if got, e = q.ChangeTimedRollout(bg, 3, RolloutPaused); e != nil || got.Changed || got.Revision != 3 {
		t.Fatalf("idempotence: %+v %v", got, e)
	}
	if _, e = q.ReviewTimed(bg, freezeRequest(4), 3); e != ErrPolicyPaused {
		t.Fatalf("new review while paused: %v", e)
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("idempotent observations mutated source")
	}
	j, e := q.Get(bg, pending.ID)
	check(t, e)
	if j.Status != Cancelled {
		t.Fatalf("queued work not retired: %+v", j)
	}
	j, e = q.Get(bg, r.ID)
	check(t, e)
	if j.Status != Running || !j.CancelRequested || j.Activating {
		t.Fatalf("claimed work not stopped: %+v", j)
	}
	got, e = q.ChangeTimedRollout(bg, 3, RolloutEnabled)
	check(t, e)
	if got != (RolloutResult{Revision: 5, Rollout: RolloutEnabled, Changed: true}) {
		t.Fatalf("wrong resume: %+v", got)
	}
	if _, e = q.EnqueueTimed(bg, review); e != ErrPolicyStale {
		t.Fatalf("resurrected pre-pause review: %v", e)
	}
	if _, e = q.BeginPairedReviewed(bg, c, r, freezePins(), 5); e != ErrPolicyStale {
		t.Fatalf("fresh revision reused old claim: %v", e)
	}
	j, e = q.Finish(bg, c, Failed)
	check(t, e)
	if j.Status != Cancelled {
		t.Fatalf("resume erased cancellation: %+v", j)
	}
	if _, e = q.ClaimReviewed(bg, 5); e != ErrIdle {
		t.Fatalf("resurrected pending job: %v", e)
	}
	q = timedReopen(t, q, root, &now)
	now = instant.Add(time.Minute)
	if _, e = q.ReviewTimed(bg, freezeRequest(4), 5); e != ErrPolicyFrozen {
		t.Fatalf("resume changed schedule: %v", e)
	}
	now = instant.Add(2 * time.Minute)
	timedSubmit(t, q, freezeRequest(4), 5)
}

func TestTimedPauseReservationRace(t *testing.T) {
	now := instant
	q, _ := timedQueue(t, timedSample(), &now)
	r, c := timedRun(t, q)
	begin := make(chan struct{})
	barrier := make(chan error, 1)
	pause := make(chan error, 1)
	go func() { <-begin; _, err := q.BeginPairedReviewed(bg, c, r, freezePins(), 1); barrier <- err }()
	go func() { <-begin; _, err := q.ChangeTimedRollout(bg, 1, RolloutPaused); pause <- err }()
	close(begin)
	b, p := <-barrier, <-pause
	a, active, e := q.Attempt(bg)
	check(t, e)
	j, e := q.Get(bg, r.ID)
	check(t, e)
	switch {
	case b == nil && p == ErrPolicyBusy:
		if !active || !j.Activating || j.CancelRequested {
			t.Fatal("pause crossed reservation")
		}
		_, e = q.SettlePaired(bg, a, Completed, false)
		check(t, e)
		if _, e = q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrPolicyBusy {
			t.Fatalf("uncleared slot lost: %v", e)
		}
		check(t, q.ClearPaired(bg, a, Completed))
		_, e = q.ChangeTimedRollout(bg, 1, RolloutPaused)
		check(t, e)
	case p == nil && b == ErrPolicyStale:
		if active || !j.CancelRequested || j.Activating {
			t.Fatal("reservation ignored committed pause")
		}
	default:
		t.Fatalf("race has no unique winner: reserve=%v pause=%v", b, p)
	}
}

func TestTimedPauseCommitRefusalAndRecovery(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedSample(), &now)
	r := freezeRequest(1)
	timedSubmit(t, q, r, 1)
	before := freezeBytes(t, root)
	now = now.Add(time.Minute)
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
	if got, e := q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrStore || commits != 1 || got != (RolloutResult{}) {
		t.Fatalf("unconfirmed result %+v %v %d", got, e, commits)
	}
	check(t, q.Close())
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("partial pause after commit refusal")
	}
	q = timedReopen(t, q, root, &now)
	if _, e := q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrTransition {
		t.Fatalf("mutation on recovery handle: %v", e)
	}
	j, e := q.Get(bg, r.ID)
	check(t, e)
	if j.Status != Pending {
		t.Fatalf("partial cancellation: %+v", j)
	}
	check(t, q.PairedOrphans(bg))
	q = timedReopen(t, q, root, &now)
	_, e = q.ReviewTimed(bg, freezeRequest(2), 1)
	check(t, e)
}

func TestTimedRolloutLimits(t *testing.T) {
	for _, mode := range []string{"preview", "manual", "v4", "revision", "manual_hold", "busy"} {
		t.Run(mode, func(t *testing.T) {
			now := instant
			s := timedSample()
			switch mode {
			case "preview":
				s.Target, s.PreviewParent = PreviewSite, "parent.test"
			case "manual":
				s.Trigger = ManualTrigger
			case "v4":
				q, _ := freezeQueue(t)
				if _, e := q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrTransition {
					t.Fatalf("v4 changed: %v", e)
				}
				return
			}
			q, root := timedQueue(t, s, &now)
			switch mode {
			case "manual", "preview":
				if _, e := q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrTransition {
					t.Fatalf("changed exempt lane: %v", e)
				}
				timedSubmit(t, q, freezeRequest(1), 1)
			case "revision":
				if _, e := q.ChangeTimedRollout(bg, 1, ""); e != ErrInvalid {
					t.Fatalf("accepted blank state: %v", e)
				}
				_, e := q.db.ExecContext(bg, "UPDATE protected_policy SET revision=? WHERE id=1", int64(math.MaxInt64-4))
				check(t, e)
				got, e := q.ChangeTimedRollout(bg, math.MaxInt64-4, RolloutPaused)
				check(t, e)
				if got.Revision != math.MaxInt64-2 {
					t.Fatalf("unexpected revision: %d", got.Revision)
				}
				if _, e = q.ChangeFreeze(bg, freezeHold(got.Revision)); e != ErrPolicyExhausted {
					t.Fatalf("would strand a paused lane: %v", e)
				}
				q = timedReopen(t, q, root, &now)
				if _, e = q.ReviewTimed(bg, freezeRequest(1), got.Revision); e != ErrPolicyPaused {
					t.Fatalf("pause lost on reopen: %v", e)
				}
				got, e = q.ChangeTimedRollout(bg, got.Revision, RolloutEnabled)
				check(t, e)
				if got.Revision != math.MaxInt64 {
					t.Fatalf("lost last resume: %d", got.Revision)
				}
				if _, e = q.ChangeTimedRollout(bg, got.Revision, RolloutPaused); e != ErrPolicyExhausted {
					t.Fatalf("exhausted pause: %v", e)
				}
			case "manual_hold":
				assertFreezeChange(t, q, freezeHold(1))
				if _, e := q.ChangeTimedRollout(bg, 2, RolloutPaused); e != ErrPolicyFrozen {
					t.Fatalf("mutated held lane: %v", e)
				}
				assertFreezeChange(t, q, freezeLift(2))
				_, e := q.ChangeTimedRollout(bg, 3, RolloutPaused)
				check(t, e)
				assertFreezeChange(t, q, freezeHold(5))
				assertFreezeChange(t, q, freezeLift(6))
				if _, e := q.ReviewTimed(bg, freezeRequest(1), 7); e != ErrPolicyPaused {
					t.Fatalf("manual lift erased automatic pause: %v", e)
				}
			case "busy":
				r, c := timedRun(t, q)
				a, e := q.BeginPairedReviewed(bg, c, r, freezePins(), 1)
				check(t, e)
				if _, e = q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrPolicyBusy {
					t.Fatalf("slot ignored: %v", e)
				}
				_, e = q.SettlePaired(bg, a, Failed, false)
				check(t, e)
				if _, e = q.ChangeTimedRollout(bg, 1, RolloutPaused); e != ErrPolicyBusy {
					t.Fatalf("uncleared slot ignored: %v", e)
				}
			}
		})
	}
}

func TestTimedStatusOnInterruptedHandle(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedSample(), &now)
	timedRun(t, q)
	_, e := q.ChangeTimedRollout(bg, 1, RolloutPaused)
	check(t, e)
	assertFreezeChange(t, q, freezeHold(3))
	q = timedReopen(t, q, root, &now)
	before := freezeBytes(t, root)
	now = time.Time{}
	s, e := q.TimedStatus(bg)
	check(t, e)
	want := TimedPolicyStatus{Manual: PolicyState{Revision: 4, Frozen: true, Reason: PolicyIncident}, Rollout: RolloutPaused, Target: PrimarySite, Trigger: AutomaticTrigger}
	if s != want || !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatalf("inspection changed/misread policy: %+v", s)
	}
}
