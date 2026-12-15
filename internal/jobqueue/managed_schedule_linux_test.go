// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/freezeschedule"
)

func managedFixture(t *testing.T, now *time.Time) (*ScheduleFixture, string) {
	t.Helper()
	root := timedRoot(t)
	f, err := InitScheduleFixture(bg, root, testOwner, freezeIdentity().Domain, func() time.Time { return *now })
	check(t, err)
	t.Cleanup(func() { check(t, f.Close()) })
	return f, root
}

func managedCreate(reason string) freezeschedule.Change {
	return freezeschedule.Change{Create: &freezeschedule.Creation{Reason: reason}}
}

func managedLift(id int64) freezeschedule.Change {
	return freezeschedule.Change{Lift: &freezeschedule.LiftRequest{ID: &id}}
}

func TestScheduleFixtureEpochAndRetainedHistory(t *testing.T) {
	now := instant
	f, root := managedFixture(t, &now)
	q := f.q
	running, claim := timedRun(t, q)
	waiting := freezeRequest(2)
	timedSubmit(t, q, waiting, 1)
	review, err := q.ReviewTimed(bg, freezeRequest(3), 1)
	check(t, err)
	before := freezeBytes(t, root)
	if g, err := f.Edit(bg, 1, managedLift(99)); err != nil || g.Revision != 1 || g.Plan.Changed() {
		t.Fatalf("nonexistent lift changed policy: %+v %v", g, err)
	}
	var field *freezeschedule.FieldError
	if _, err = f.Edit(bg, 1, managedCreate("  ")); !errors.As(err, &field) || field.Field != "reason" {
		t.Fatal("bad reason was not rejected before writes", err)
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("invalid/no-op edit changed durable bytes")
	}

	start, end := now.Add(time.Minute), now.Add(2*time.Minute)
	odd := time.FixedZone("offset seconds", 3630)
	input := managedCreate("  maintenance  ")
	from, until := start.In(odd), end.In(odd)
	input.Create.StartsAt, input.Create.EndsAt = &from, &until
	server, err := f.Edit(bg, 1, input)
	check(t, err)
	if server.Revision != 3 || server.Plan.Created.ID != 1 || server.Plan.Created.Reason != "maintenance" ||
		!server.Plan.Created.StartsAt.Equal(start.Truncate(time.Second)) || !server.Plan.Created.EndsAt.Equal(end.Truncate(time.Second)) ||
		server.Plan.Created.StartsAt.Location() != time.UTC {
		t.Fatal("wrong durable scheduled freeze")
	}
	wait, err := q.Get(bg, waiting.ID)
	check(t, err)
	run, err := q.Get(bg, running.ID)
	check(t, err)
	if wait.Status != Cancelled || run.Status != Running || !run.CancelRequested || run.Activating {
		t.Fatal("edit failed to retire both prior intents")
	}
	if _, err := q.EnqueueTimed(bg, review); err != ErrPolicyStale {
		t.Fatalf("old review was reusable: %v", err)
	}
	if _, err := q.BeginPairedReviewed(bg, claim, running, freezePins(), 3); err != ErrTransition {
		t.Fatal("a management-only profile returned an activation slot")
	}
	j, err := q.Finish(bg, claim, Failed)
	check(t, err)
	if j.Status != Cancelled {
		t.Fatal("retirement was not sticky")
	}
	now = start.Truncate(time.Second)
	if _, err := q.ReviewTimed(bg, freezeRequest(4), 3); err != ErrPolicyFrozen {
		t.Fatalf("persisted newly scheduled hold was not enforced: %v", err)
	}

	app := q.pair.Domain
	create := managedCreate("app time")
	create.Create.Domain, create.Create.EndsAt = &app, &end
	appEdit, err := f.Edit(bg, 3, create)
	check(t, err)
	view, err := f.Inspect(bg, now)
	check(t, err)
	if appEdit.Revision != 5 || view.View.ActiveID == nil || *view.View.ActiveID != appEdit.Plan.Created.ID {
		t.Fatal("same-end tie did not prefer app scope")
	}
	already := freezeBytes(t, root)
	if _, err := f.Edit(bg, 3, managedLift(1)); err != ErrPolicyStale {
		t.Fatalf("stale expected revision changed current history: %v", err)
	}
	if !bytes.Equal(already, freezeBytes(t, root)) {
		t.Fatal("stale editor changed bytes")
	}
	who := "synthetic operator"
	replacement, err := f.Edit(bg, 5, freezeschedule.Change{Replace: &freezeschedule.Replacement{
		ID:  appEdit.Plan.Created.ID,
		New: freezeschedule.Creation{Domain: &app, Reason: "corrected scope window", By: &who},
	}})
	check(t, err)
	if replacement.Revision != 7 || replacement.Plan.Created.ID != 3 ||
		len(replacement.Plan.Lifted) != 1 || replacement.Plan.Lifted[0].ID != 2 ||
		replacement.Plan.Lifted[0].LiftedAt != nil || len(replacement.Plan.Calendar.Rows) != 3 ||
		replacement.Plan.Calendar.Rows[1].LiftedAt == nil || *replacement.Plan.Calendar.Rows[1].LiftedBy != who {
		t.Fatal("replacement did not preserve prior history and allocate a fresh ID")
	}
	// A mutable caller result cannot affect the persisted source.
	*replacement.Plan.Created.Domain = "no-leak.test"
	_, err = f.Edit(bg, 7, freezeschedule.Change{Lift: &freezeschedule.LiftRequest{Domain: &app, By: &who}})
	check(t, err)
	if _, err := q.ReviewTimed(bg, freezeRequest(5), 9); err != ErrPolicyFrozen {
		t.Fatal("app lift dropped the server hold")
	}
	done, err := f.Edit(bg, 9, managedLift(1))
	check(t, err)
	if done.Revision != 11 || len(done.Plan.Lifted) != 1 {
		t.Fatal("exact server lift was not committed")
	}
	if _, err := q.EnqueueTimed(bg, review); err != ErrPolicyStale {
		t.Fatal("lift revived a previous review")
	}
	check(t, f.Close())
	again, err := OpenScheduleFixture(bg, root, testOwner, app, func() time.Time { return now })
	check(t, err)
	defer again.Close()
	v, err := again.Inspect(bg, now)
	check(t, err)
	if v.Revision != 11 || v.Calendar.LastID != 3 || len(v.View.VisibleIDs) != 0 || len(v.View.AllIDs) != 3 ||
		v.View.ActiveID != nil || !reflect.DeepEqual(v.View.States, []freezeschedule.State{freezeschedule.Lifted, freezeschedule.Lifted, freezeschedule.Lifted}) {
		t.Fatal("reopen lost management history or restored a hold")
	}
	_, err = again.q.ReviewTimed(bg, freezeRequest(6), 11)
	check(t, err)
}

func TestScheduleFixtureConcurrentEditCAS(t *testing.T) {
	now := instant
	f, _ := managedFixture(t, &now)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, reason := range []string{"one", "two"} {
		go func() {
			<-start
			_, err := f.Edit(bg, 1, managedCreate(reason))
			results <- err
		}()
	}
	close(start)
	a, b := <-results, <-results
	if !(a == nil && b == ErrPolicyStale || b == nil && a == ErrPolicyStale) {
		t.Fatalf("competing edits did not produce one winner: %v, %v", a, b)
	}
	v, err := f.Inspect(bg, now)
	check(t, err)
	if len(v.Calendar.Rows) != 1 || v.Revision != 3 || v.View.ActiveID == nil || *v.View.ActiveID != 1 {
		t.Fatal("multiple CAS results or inconsistent schedule")
	}
}

func TestScheduleFixtureRefusedCommitDoesNotPartiallyRetire(t *testing.T) {
	now := instant
	f, root := managedFixture(t, &now)
	pending := freezeRequest(1)
	timedSubmit(t, f.q, pending, 1)
	unchanged := freezeBytes(t, root)
	hits := 0
	check(t, f.q.db.Raw(func(c any) error {
		c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, op, _, _ string) int {
			if action == sqlite3.SQLITE_TRANSACTION && op == "COMMIT" {
				hits++
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	g, err := f.Edit(bg, 1, managedCreate("will fail at COMMIT"))
	if !errors.Is(err, ErrScheduleUncertain) || !errors.Is(err, ErrStore) || hits != 1 || !reflect.DeepEqual(g, ScheduleChange{}) {
		t.Fatalf("unverified commit produced plan result: %+v %v", g, err)
	}
	if _, err := f.Edit(bg, 1, managedCreate("retry")); err != ErrScheduleUncertain || hits != 1 {
		t.Fatal("ambiguous change was replayed")
	}
	check(t, f.Close())
	if !bytes.Equal(unchanged, freezeBytes(t, root)) {
		t.Fatal("failed commit partly persisted history/epoch/retirement")
	}
	noClock := func() time.Time { t.Fatal("opening/inspection sampled the guard clock"); return time.Time{} }
	again, err := OpenScheduleFixture(bg, root, testOwner, freezeIdentity().Domain, noClock)
	check(t, err)
	defer again.Close()
	status, err := again.Inspect(bg, now)
	check(t, err)
	j, err := again.q.Get(bg, pending.ID)
	check(t, err)
	if status.Revision != 1 || len(status.Calendar.Rows) != 0 || j.Status != Pending {
		t.Fatal("inspection after a refused commit found a partial mutation")
	}
	if _, err := again.Edit(bg, 1, managedCreate("must not edit interrupted handle")); err != ErrTransition {
		t.Fatal("interrupted management handle permitted a fresh edit")
	}
}

func TestScheduleFixtureFormatFence(t *testing.T) {
	now := instant
	f, root := managedFixture(t, &now)
	domain := f.q.pair.Domain
	marker, err := os.ReadFile(filepath.Join(root, pairedMarker))
	check(t, err)
	db := freezeBytes(t, root)
	if !strings.HasPrefix(string(marker), "NJQ6 ") || string(db[68:72]) != "NJQ6" || binary.BigEndian.Uint32(db[60:64]) != 6 {
		t.Fatal("fixture was not separately versioned")
	}
	if _, err := f.q.ChangeFreeze(bg, freezeHold(1)); err != ErrTransition {
		t.Fatal("disposable management profile allowed an unrelated manual hold")
	}
	if _, err := f.q.ChangeTimedRollout(bg, 1, RolloutPaused); err != ErrTransition {
		t.Fatal("disposable management profile allowed changing its rollout lane")
	}
	r, c := timedRun(t, f.q)
	if _, err := f.q.BeginPairedReviewed(bg, c, r, freezePins(), 1); err != ErrTransition {
		t.Fatal("new profile opened an activation slot")
	}
	_, err = f.q.Finish(bg, c, Failed)
	check(t, err)
	check(t, f.Close())
	if q, err := OpenTimedPaired(bg, root, testOwner, domain, func() time.Time { return now }); q != nil || err != ErrLab {
		t.Fatal("NJQ5 adopted managed history")
	}
	if q, err := OpenFreezePaired(bg, root, testOwner, domain); q != nil || err != ErrLab {
		t.Fatal("NJQ4 adopted managed history")
	}
	if other, err := OpenScheduleFixture(bg, root, testOwner, "peer.example.test", func() time.Time { return now }); other != nil || err != ErrLab {
		t.Fatal("incorrect lane adopted history")
	}
	q, other := timedQueue(t, timedSample(), &now)
	check(t, q.Close())
	before := freezeBytes(t, other)
	if m, err := OpenScheduleFixture(bg, other, testOwner, domain, func() time.Time { return now }); m != nil || err != ErrLab {
		t.Fatal("NJQ6 adopted a legacy timed ledger")
	}
	if !bytes.Equal(before, freezeBytes(t, other)) {
		t.Fatal("probe modified legacy fixture bytes")
	}
}

func TestScheduleFixtureRejectsInconsistentHistory(t *testing.T) {
	now := instant
	f, root := managedFixture(t, &now)
	edit, err := f.Edit(bg, 1, managedCreate("scheduled maintenance"))
	check(t, err)
	// Alter only the disposable test store to demonstrate validation of
	// canonical history, not just the private digest or queue profile.
	p := *f.q.pair
	body := `{"apps":["` + p.Domain + `"],"last_id":0,"rows":[],"extra":true}`
	_, err = f.q.db.ExecContext(bg, "UPDATE timed_fixture SET snapshot=?,checked=?,digest=?",
		body, now.UnixMicro(), f.q.timedDigest(p, body, now.UnixMicro()))
	check(t, err)
	v, err := f.Inspect(bg, now)
	if err != ErrLab || !reflect.DeepEqual(v, ScheduleStatus{}) {
		t.Fatal("invalid persisted history produced an observation")
	}
	if r, err := f.Edit(bg, edit.Revision, managedLift(1)); !errors.Is(err, ErrScheduleUncertain) || !reflect.DeepEqual(r, ScheduleChange{}) {
		t.Fatal("invalid persisted history allowed an edit")
	}
	check(t, f.Close())
	if other, err := OpenScheduleFixture(bg, root, testOwner, p.Domain, func() time.Time { return now }); other != nil || err != ErrLab {
		t.Fatal("invalid persisted history was adopted on reopen")
	}
}

func TestScheduleFixtureCapStillLetsOperatorLift(t *testing.T) {
	now := instant
	f, root := managedFixture(t, &now)
	reason := "a" + strings.Repeat("\x00", freezeschedule.MaxReason-2) + "z"
	by := strings.Repeat("\x00", managedActorBytes)
	revision := int64(1)
	for i := 0; i < managedHistoryLimit; i++ {
		req := managedCreate(reason)
		req.Create.By = &by
		r, err := f.Edit(bg, revision, req)
		check(t, err)
		revision = r.Revision
	}
	before := freezeBytes(t, root)
	if _, err := f.Edit(bg, revision, managedCreate("full")); !errors.Is(err, freezeschedule.ErrCapacity) {
		t.Fatal("fixture silently overwrote history")
	}
	if !bytes.Equal(before, freezeBytes(t, root)) {
		t.Fatal("capacity refusal changed history")
	}
	lifted, err := f.Edit(bg, revision, freezeschedule.Change{Lift: &freezeschedule.LiftRequest{By: &by}})
	check(t, err)
	if len(lifted.Plan.Lifted) != managedHistoryLimit || len(lifted.Plan.Calendar.Rows) != managedHistoryLimit {
		t.Fatal("fixture could not lift and retain its full history")
	}
}

func TestScheduleFixtureRevisionHeadroom(t *testing.T) {
	now := instant
	f, _ := managedFixture(t, &now)
	_, err := f.q.db.ExecContext(bg, "UPDATE protected_policy SET revision=? WHERE id=1", int64(math.MaxInt64-4))
	check(t, err)
	first, err := f.Edit(bg, math.MaxInt64-4, managedCreate("server window"))
	check(t, err)
	if first.Revision != math.MaxInt64-2 {
		t.Fatal("wrong remaining revision")
	}
	app := f.q.pair.Domain
	x := managedCreate("app window")
	x.Create.Domain = &app
	if _, err := f.Edit(bg, first.Revision, x); err != ErrPolicyExhausted {
		t.Fatal("fixture would strand a scope without a lift")
	}
	last, err := f.Edit(bg, first.Revision, managedLift(1))
	check(t, err)
	if last.Revision != math.MaxInt64 {
		t.Fatal("last lift was unavailable")
	}
}

func TestScheduleFixtureEditRacesAdmission(t *testing.T) {
	now := instant
	f, _ := managedFixture(t, &now)
	r := freezeRequest(1)
	review, err := f.q.ReviewTimed(bg, r, 1)
	check(t, err)
	start := make(chan struct{})
	admitted := make(chan error, 1)
	edited := make(chan error, 1)
	go func() { <-start; _, err := f.q.EnqueueTimed(bg, review); admitted <- err }()
	go func() { <-start; _, err := f.Edit(bg, 1, managedCreate("sample freeze")); edited <- err }()
	close(start)
	a, e := <-admitted, <-edited
	check(t, e)
	j, err := f.q.Get(bg, r.ID)
	if a == nil && (err != nil || j.Status != Cancelled) || a == ErrPolicyStale && err != ErrUnknown ||
		a != nil && a != ErrPolicyStale {
		t.Fatalf("old grant survived a racing schedule change: admit=%v observed=%+v %v", a, j, err)
	}
	if _, err := f.q.ReviewTimed(bg, freezeRequest(2), 3); err != ErrPolicyFrozen {
		t.Fatal("queue did not read the newly committed schedule")
	}
}
