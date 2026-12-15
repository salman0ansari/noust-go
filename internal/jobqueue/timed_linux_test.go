// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/deployguard"
	"github.com/salman0ansari/noust-go/internal/freezeschedule"
)

func timedSample() TimedSnapshot {
	return TimedSnapshot{Domain: freezeIdentity().Domain, Target: PrimarySite,
		Trigger: AutomaticTrigger, Rollout: RolloutEnabled, Rows: []freezeschedule.Row{}}
}

func timedWindow() TimedSnapshot {
	s := timedSample()
	end := instant.Add(2 * time.Minute)
	s.Rows = []freezeschedule.Row{{ID: 1, StartsAt: instant.Add(time.Minute), EndsAt: &end}}
	return s
}

func timedRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "noust-queue-timed-")
	check(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "ledger")
}
func timedQueue(t *testing.T, s TimedSnapshot, now *time.Time) (*Queue, string) {
	t.Helper()
	root := timedRoot(t)
	p := freezeIdentity()
	p.Domain = s.Domain
	q, err := InitTimedPaired(bg, root, testOwner, p, s, func() time.Time { return *now })
	check(t, err)
	t.Cleanup(func() { check(t, q.Close()) })
	return q, root
}
func timedReopen(t *testing.T, q *Queue, root string, now *time.Time) *Queue {
	t.Helper()
	check(t, q.Close())
	next, err := OpenTimedPaired(bg, root, testOwner, q.pair.Domain, func() time.Time { return *now })
	check(t, err)
	t.Cleanup(func() { check(t, next.Close()) })
	return next
}

func timedSubmit(t *testing.T, q *Queue, req Request, epoch int64) Job {
	t.Helper()
	r, err := q.ReviewTimed(bg, req, epoch)
	check(t, err)
	j, err := q.EnqueueTimed(bg, r)
	check(t, err)
	if j.Status != Pending || j.Request != req {
		t.Fatal("wrong admitted request")
	}
	return j
}
func timedRun(t *testing.T, q *Queue) (Request, Claim) {
	t.Helper()
	r := freezeRequest(1)
	timedSubmit(t, q, r, 1)
	c, err := q.ClaimReviewed(bg, 1)
	check(t, err)
	if c.Job.Status != Running || c.Job.Request != r {
		t.Fatal("wrong claimed request")
	}
	return r, c
}

// These outcomes were produced by the pinned Python gate_for oracle, not
// by invoking the Go predicate to manufacture fixture expectations.
func TestTimedPinnedGuardAtQueueBoundary(t *testing.T) {
	raw, err := os.ReadFile("../deployguard/testdata/cases.json")
	check(t, err)
	var cases []struct {
		Name, Domain               string
		Preview, Automatic, Paused bool
		Rows                       []freezeschedule.Row
		Now                        time.Time
		Kind                       deployguard.Kind
	}
	check(t, json.Unmarshal(raw, &cases))
	if len(cases) != 64 {
		t.Fatalf("expected all 64 oracle cases, got %d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := timedSample()
			s.Domain, s.Rows = c.Domain, c.Rows
			if c.Preview {
				s.Target, s.PreviewParent = PreviewSite, "parent.example.test"
			}
			if !c.Automatic {
				s.Trigger = ManualTrigger
			}
			if c.Paused {
				s.Rollout = RolloutPaused
			}
			q, _ := timedQueue(t, s, &c.Now)
			req := freezeRequest(1)
			req.Domain = c.Domain
			review, err := q.ReviewTimed(bg, req, 1)
			switch c.Kind {
			case deployguard.Open:
				check(t, err)
				job, e := q.EnqueueTimed(bg, review)
				check(t, e)
				claim, e := q.ClaimReviewed(bg, 1)
				check(t, e)
				attempt, e := q.BeginPairedReviewed(bg, claim, req, freezePins(), 1)
				check(t, e)
				if !job.CreatedAt.Equal(c.Now) || !claim.Job.StartedAt.Equal(c.Now) || !attempt.Job.Activating {
					t.Fatal("did not reach reviewed activation")
				}
				return
			case deployguard.Frozen:
				if err != ErrPolicyFrozen {
					t.Fatalf("expected freeze, got %v", err)
				}
			case deployguard.Paused:
				if err != ErrPolicyPaused {
					t.Fatalf("expected pause, got %v", err)
				}
			default:
				t.Fatalf("unknown oracle kind: %q", c.Kind)
			}
			if review != (TimedReview{}) {
				t.Fatal("denial returned a review")
			}
			if _, e := q.Get(bg, req.ID); e != ErrUnknown {
				t.Fatal("denial created a job")
			}
		})
	}
}

func TestTimedTransitionsAndNoRevival(t *testing.T) {
	for _, phase := range []string{"admission", "claim", "reservation"} {
		for _, point := range []string{"start", "end", "elapsed"} {
			t.Run(phase+"/"+point, func(t *testing.T) {
				now := instant
				s := timedWindow()
				// Offset seconds cannot be represented as JSON RFC3339. Exact
				// instant semantics must survive serialization and reopening.
				odd := time.FixedZone("odd", 3630)
				s.Rows[0].StartsAt = s.Rows[0].StartsAt.In(odd)
				*s.Rows[0].EndsAt = s.Rows[0].EndsAt.In(odd)
				q, _ := timedQueue(t, s, &now)
				req := freezeRequest(1)
				review, err := q.ReviewTimed(bg, req, 1)
				check(t, err)
				if phase != "admission" {
					_, err = q.EnqueueTimed(bg, review)
					check(t, err)
				}
				var claim Claim
				if phase == "reservation" {
					claim, err = q.ClaimReviewed(bg, 1)
					check(t, err)
					// A forged display copy cannot replace the committed instant.
					claim.Job.CreatedAt = instant.Add(24 * time.Hour)
				}
				want := ErrPolicyStale
				switch point {
				case "start":
					now = instant.Add(time.Minute)
					want = ErrPolicyFrozen
				case "end":
					now = instant.Add(2 * time.Minute)
				case "elapsed":
					now = instant.Add(10 * time.Minute)
				}
				switch phase {
				case "admission":
					j, e := q.EnqueueTimed(bg, review)
					if e != want || j != (Job{}) {
						t.Fatalf("admitted: %+v %v", j, e)
					}
					if _, e = q.Get(bg, req.ID); e != ErrUnknown {
						t.Fatal("denial inserted a row")
					}
				case "claim":
					c, e := q.ClaimReviewed(bg, 1)
					if e != want || c != (Claim{}) {
						t.Fatalf("claimed: %+v %v", c, e)
					}
					j, e := q.Get(bg, req.ID)
					check(t, e)
					if j.Status != Cancelled || j.StartedAt != nil || !j.FinishedAt.Equal(now) {
						t.Fatalf("not retired: %+v", j)
					}
				case "reservation":
					a, e := q.BeginPairedReviewed(bg, claim, req, freezePins(), 1)
					if e != want || a != (PairedAttempt{}) {
						t.Fatalf("reserved: %+v %v", a, e)
					}
					j, e := q.Get(bg, req.ID)
					check(t, e)
					if !j.CancelRequested || j.Activating || j.Status != Running {
						t.Fatalf("not marked: %+v", j)
					}
				}
				if _, active, e := q.Attempt(bg); e != nil || active {
					t.Fatalf("created a slot: %v", e)
				}
				now = instant.Add(12 * time.Minute)
				switch phase {
				case "admission":
					if _, e := q.EnqueueTimed(bg, review); e != ErrPolicyStale {
						t.Fatalf("revived review: %v", e)
					}
				case "claim":
					if _, e := q.ClaimReviewed(bg, 1); e != ErrIdle {
						t.Fatalf("revived pending request: %v", e)
					}
				case "reservation":
					if _, e := q.BeginPairedReviewed(bg, claim, req, freezePins(), 1); e != ErrTransition {
						t.Fatalf("revived claim: %v", e)
					}
					j, e := q.Finish(bg, claim, Failed)
					check(t, e)
					if j.Status != Cancelled {
						t.Fatalf("cancellation lost: %+v", j)
					}
				}
				timedSubmit(t, q, freezeRequest(2), 1)
			})
		}
	}
}

func TestTimedSkippedWindowsAndScope(t *testing.T) {
	for _, mode := range []string{"other", "empty", "lifted", "preview"} {
		t.Run(mode, func(t *testing.T) {
			now := instant
			s := timedWindow()
			switch mode {
			case "other":
				other := "other.example.test"
				s.Rows[0].Domain = &other
			case "empty":
				s.Rows[0].StartsAt = *s.Rows[0].EndsAt
			case "lifted":
				lifted := instant.Add(-time.Hour)
				s.Rows[0].LiftedAt = &lifted
			case "preview":
				s.Target, s.PreviewParent, s.Rollout = PreviewSite, "parent.example.test", RolloutPaused
			}
			q, _ := timedQueue(t, s, &now)
			r, c := timedRun(t, q)
			now = instant.Add(3 * time.Minute)
			_, err := q.BeginPairedReviewed(bg, c, r, freezePins(), 1)
			check(t, err)
		})
	}
}

func TestTimedClosedPaths(t *testing.T) {
	now := instant
	s := timedWindow()
	domain := s.Domain
	s.Rows[0].Domain = &domain
	q, root := timedQueue(t, s, &now)
	// Mutating the seed or a pointer retained by a caller cannot change
	// the persisted app, trigger, rollout, or schedule.
	domain = "other.example.test"
	s.Rows[0].StartsAt = instant.Add(3 * time.Hour)
	s.Trigger = ManualTrigger
	s.Target = PreviewSite
	s.Rows = nil
	req := freezeRequest(1)
	r, err := q.ReviewTimed(bg, req, 1)
	check(t, err)
	if _, e := q.EnqueueReviewed(bg, req, 1); e != ErrTransition {
		t.Fatalf("bare epoch: %v", e)
	}
	if _, e := q.Enqueue(bg, req); e != ErrTransition {
		t.Fatalf("legacy admission: %v", e)
	}
	if _, e := q.Claim(bg); e != ErrTransition {
		t.Fatalf("legacy claim: %v", e)
	}
	if _, e := q.EnqueueTimed(bg, TimedReview{}); e != ErrTransition {
		t.Fatalf("blank receipt: %v", e)
	}
	rollback := req
	rollback.Type = Rollback
	if _, e := q.ReviewTimed(bg, rollback, 1); e != ErrTransition {
		t.Fatalf("rollback: %v", e)
	}
	other, _ := timedQueue(t, timedSample(), &now)
	if _, e := other.EnqueueTimed(bg, r); e != ErrTransition {
		t.Fatalf("cross-ledger receipt: %v", e)
	}
	if _, e := OpenTimedPaired(bg, root, testOwner, req.Domain, time.Now); e != ErrLocked {
		t.Fatalf("duplicate lease: %v", e)
	}
	now = instant.Add(time.Minute)
	if _, e := q.EnqueueTimed(bg, r); e != ErrPolicyFrozen {
		t.Fatalf("mutated snapshot: %v", e)
	}
	check(t, q.Close())
	before := freezeBytes(t, root)
	if _, e := OpenFreezePaired(bg, root, testOwner, req.Domain); e != ErrLab {
		t.Fatalf("v4 opened v5: %v", e)
	}
	if _, e := OpenPaired(bg, root, testOwner, req.Domain); e != ErrLab {
		t.Fatalf("v2 opened v5: %v", e)
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("legacy opener touched fixture")
	}
	q = timedReopen(t, q, root, &now)
	if _, e := q.EnqueueTimed(bg, r); e != ErrTransition {
		t.Fatalf("replayed receipt: %v", e)
	}
	if _, e := q.ReviewTimed(bg, req, 1); e != ErrPolicyFrozen {
		t.Fatalf("lost schedule: %v", e)
	}
	now = instant
	if _, e := q.ReviewTimed(bg, req, 1); e != ErrLab {
		t.Fatalf("clock reversal: %v", e)
	}
	now = time.Time{}
	if _, e := q.ReviewTimed(bg, req, 1); e != ErrLab {
		t.Fatalf("missing clock: %v", e)
	}
	v4, path := freezeQueue(t)
	check(t, v4.Close())
	if _, e := OpenTimedPaired(bg, path, testOwner, req.Domain, time.Now); e != ErrLab {
		t.Fatalf("v5 opened v4: %v", e)
	}
}

func TestTimedRejectsUnavailableMetadata(t *testing.T) {
	changes := map[string]func(*TimedSnapshot){
		"nil_rows":               func(s *TimedSnapshot) { s.Rows = nil },
		"no_class":               func(s *TimedSnapshot) { s.Target = "" },
		"no_source":              func(s *TimedSnapshot) { s.Trigger = "" },
		"no_state":               func(s *TimedSnapshot) { s.Rollout = "" },
		"wrong_app":              func(s *TimedSnapshot) { s.Domain = "other.test" },
		"preview_without_parent": func(s *TimedSnapshot) { s.Target = PreviewSite },
		"primary_with_parent":    func(s *TimedSnapshot) { s.PreviewParent = "parent.test" },
		"foreign":                func(s *TimedSnapshot) { s.Rows[0].Domain = new(string); *s.Rows[0].Domain = "other.com" },
		"duplicate":              func(s *TimedSnapshot) { s.Rows = append(s.Rows, s.Rows[0]) },
		"precision":              func(s *TimedSnapshot) { s.Rows[0].StartsAt = instant.Add(time.Nanosecond) },
		"too_many":               func(s *TimedSnapshot) { s.Rows = make([]freezeschedule.Row, maxTimedRows+1) },
	}
	for label, change := range changes {
		t.Run(label, func(t *testing.T) {
			root := timedRoot(t)
			s := timedWindow()
			change(&s)
			if _, e := InitTimedPaired(bg, root, testOwner, freezeIdentity(), s, time.Now); e != ErrInvalid {
				t.Fatalf("accepted invalid seed: %v", e)
			}
			if _, e := os.Stat(root); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("invalid input created a ledger")
			}
		})
	}
	for _, phase := range []string{"admission", "claim", "reservation"} {
		t.Run("lost_"+phase, func(t *testing.T) {
			now := instant
			q, root := timedQueue(t, timedWindow(), &now)
			req := freezeRequest(1)
			r, err := q.ReviewTimed(bg, req, 1)
			check(t, err)
			var c Claim
			if phase != "admission" {
				_, err = q.EnqueueTimed(bg, r)
				check(t, err)
			}
			if phase == "reservation" {
				c, err = q.ClaimReviewed(bg, 1)
				check(t, err)
			}
			_, err = q.db.ExecContext(bg, "DELETE FROM timed_fixture")
			check(t, err)
			before := freezeBytes(t, root)
			switch phase {
			case "admission":
				_, err = q.EnqueueTimed(bg, r)
			case "claim":
				_, err = q.ClaimReviewed(bg, 1)
			case "reservation":
				_, err = q.BeginPairedReviewed(bg, c, req, freezePins(), 1)
			}
			if err != ErrLab || !bytes.Equal(before, freezeBytes(t, root)) {
				t.Fatalf("metadata loss not atomic: %v", err)
			}
			check(t, q.Close())
			if _, e := OpenTimedPaired(bg, root, testOwner, req.Domain, time.Now); e != ErrLab {
				t.Fatalf("opened incomplete state: %v", e)
			}
		})
	}
}

func TestTimedDenialCommitRefusal(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedWindow(), &now)
	r := freezeRequest(1)
	timedSubmit(t, q, r, 1)
	now = instant.Add(time.Minute)
	before := freezeBytes(t, root)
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
	if c, e := q.ClaimReviewed(bg, 1); e != ErrStore || c != (Claim{}) || commits != 1 {
		t.Fatalf("denial claimed despite failed commit: %+v %v attempts=%d", c, e, commits)
	}
	check(t, q.Close())
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("failed commit partially updated ledger")
	}
	q = timedReopen(t, q, root, &now)
	j, err := q.Get(bg, r.ID)
	check(t, err)
	if j.Status != Pending {
		t.Fatalf("failed commit changed queue: %+v", j)
	}
	if _, e := q.ClaimReviewed(bg, 1); e != ErrTransition {
		t.Fatalf("recovery handle revived approval: %v", e)
	}
	check(t, q.PairedOrphans(bg))
	j, err = q.Get(bg, r.ID)
	check(t, err)
	if j.Status != Failed || !j.Interrupted {
		t.Fatalf("orphan not retired: %+v", j)
	}
	if _, e := q.ReviewTimed(bg, freezeRequest(2), 1); e != ErrTransition {
		t.Fatalf("recovery issued review: %v", e)
	}
}

func TestTimedRecoverySettlesOnlyRecordedSlot(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedWindow(), &now)
	r, c := timedRun(t, q)
	a, err := q.BeginPairedReviewed(bg, c, r, freezePins(), 1)
	check(t, err)
	now = instant.Add(time.Minute)
	q = timedReopen(t, q, root, &now)
	if _, e := q.ReviewTimed(bg, freezeRequest(2), 1); e != ErrTransition {
		t.Fatalf("recovery issued review: %v", e)
	}
	if _, e := q.BeginPairedReviewed(bg, c, r, freezePins(), 1); e != ErrTransition {
		t.Fatalf("recovery re-ran old switch: %v", e)
	}
	seen, active, e := q.Attempt(bg)
	check(t, e)
	if !active || a.Tag != seen.Tag || a.Attempt != seen.Attempt {
		t.Fatal("window invalidated recorded evidence")
	}
	now = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	done, e := q.SettlePaired(bg, seen, Failed, true)
	check(t, e)
	if done.Status != Failed || !done.Interrupted {
		t.Fatalf("invalid settlement: %+v", done)
	}
	check(t, q.ClearPaired(bg, seen, Failed))
	q = timedReopen(t, q, root, &now)
	if _, e := q.ReviewTimed(bg, freezeRequest(2), 1); e != ErrLab {
		t.Fatalf("bad clock admitted new work: %v", e)
	}
	now = instant.Add(time.Minute)
	if _, e := q.ReviewTimed(bg, freezeRequest(2), 1); e != ErrPolicyFrozen {
		t.Fatalf("reopen lost schedule: %v", e)
	}
}

func TestTimedHoldAndContextRollback(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedWindow(), &now)
	r, c := timedRun(t, q)
	waiting := freezeRequest(2)
	timedSubmit(t, q, waiting, 1)
	old, e := q.ReviewTimed(bg, freezeRequest(3), 1)
	check(t, e)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	before := freezeBytes(t, root)
	now = instant.Add(time.Minute)
	// Force cancellation after the gate has scheduled a durable denial
	// but before commit. No job or watermark may be partially changed.
	_, e = guardTransaction(ctx, q, func(tx *sql.Tx) (struct{}, error) {
		j, err := q.get(ctx, tx, r.ID)
		if err != nil {
			return struct{}{}, err
		}
		_, err = q.checkTimed(ctx, tx, j.CreatedAt.UnixMicro(), &j)
		cancel()
		return struct{}{}, err
	})
	if !errors.Is(e, context.Canceled) || !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatalf("denial rollback: %v", e)
	}
	now = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	assertFreezeChange(t, q, freezeHold(1))
	assertFreezeChange(t, q, freezeLift(2))
	if _, e := q.EnqueueTimed(bg, old); e != ErrPolicyStale {
		t.Fatalf("held review revived: %v", e)
	}
	if _, e := q.BeginPairedReviewed(bg, c, r, freezePins(), 1); e != ErrPolicyStale {
		t.Fatalf("held claim revived: %v", e)
	}
	q = timedReopen(t, q, root, &now)
	check(t, q.PairedOrphans(bg))
	for _, id := range []string{r.ID, waiting.ID} {
		j, e := q.Get(bg, id)
		check(t, e)
		if j.Status != Cancelled || j.FinishedAt == nil || j.FinishedAt.Year() > 9999 {
			t.Fatalf("bad cancellation %+v", j)
		}
	}
}

func TestTimedConsistentSnapshotRequired(t *testing.T) {
	for _, change := range []string{"state", "digest", "missing_start", "unknown_field", "bad_clock"} {
		t.Run(change, func(t *testing.T) {
			now := instant
			q, root := timedQueue(t, timedWindow(), &now)
			var raw string
			var last int64
			check(t, q.db.QueryRowContext(bg, "SELECT snapshot, checked FROM timed_fixture WHERE id=1").Scan(&raw, &last))
			digest := q.timedDigest(*q.pair, raw, last)
			switch change {
			case "state":
				raw = strings.Replace(raw, "automatic", "manual", 1)
			case "digest":
				digest[0] ^= 1
			case "missing_start":
				raw = strings.Replace(raw, `"starts_at":"2026-12-13T04:12:39.123456Z",`, "", 1)
				digest = q.timedDigest(*q.pair, raw, last)
			case "unknown_field":
				raw = strings.Replace(raw, "{", `{"unknown":false,`, 1)
				digest = q.timedDigest(*q.pair, raw, last)
			case "bad_clock":
				last = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
				digest = q.timedDigest(*q.pair, raw, last)
			}
			_, err := q.db.ExecContext(bg, "UPDATE timed_fixture SET snapshot=?, checked=?, digest=? WHERE id=1", raw, last, digest)
			check(t, err)
			before := freezeBytes(t, root)
			if _, err = q.ReviewTimed(bg, freezeRequest(1), 1); err != ErrLab {
				t.Fatalf("accepted broken record: %v", err)
			}
			check(t, q.Close())
			if _, err = OpenTimedPaired(bg, root, testOwner, freezeIdentity().Domain, time.Now); err != ErrLab {
				t.Fatalf("reopened broken record: %v", err)
			}
			if !bytes.Equal(before, freezeBytes(t, root)) {
				t.Fatal("invalid state triggered a write")
			}
		})
	}
}

func TestTimedUpdateAndConcurrentClaims(t *testing.T) {
	now := instant
	q, _ := timedQueue(t, timedSample(), &now)
	req := freezeRequest(1)
	req.Type = Update
	timedSubmit(t, q, req, 1)
	claims := make(chan Claim, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			c, e := q.ClaimReviewed(bg, 1)
			if e != nil {
				errs <- e
				return
			}
			claims <- c
		}()
	}
	var c Claim
	got, idle := 0, 0
	for range 2 {
		select {
		case c = <-claims:
			got++
		case e := <-errs:
			if e != ErrIdle {
				t.Fatalf("unexpected claim error: %v", e)
			}
			idle++
		}
	}
	if got != 1 || idle != 1 {
		t.Fatal("claim race did not have a unique winner")
	}
	if _, e := q.BeginPaired(bg, c, req, freezePins()); e != ErrTransition {
		t.Fatalf("unreviewed activation: %v", e)
	}
	pins := freezePins()
	pins.Before = freezeRequest(2).ReleaseID
	pins.BeforeTree, pins.BeforeIndex = pins.TargetTree, pins.TargetIndex
	a, err := q.BeginPairedReviewed(bg, c, req, pins, 1)
	check(t, err)
	if !a.Job.Activating || a.Request != req {
		t.Fatal("lost update reservation")
	}
	if _, e := q.ChangeFreeze(bg, freezeHold(1)); e != ErrPolicyBusy {
		t.Fatalf("manual hold ignored slot: %v", e)
	}
	if _, e := q.SettlePaired(bg, a, Completed, false); e != nil {
		t.Fatalf("settlement: %v", e)
	}
	if _, e := q.ChangeFreeze(bg, freezeHold(1)); e != ErrPolicyBusy {
		t.Fatalf("manual hold ignored uncleared slot: %v", e)
	}
	check(t, q.ClearPaired(bg, a, Completed))
	assertFreezeChange(t, q, freezeHold(1))
}
