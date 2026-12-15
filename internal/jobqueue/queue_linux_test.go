// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

var (
	bg        = context.Background()
	testOwner = Owner{ProjectID: 3, EnvironmentID: 7}
	instant   = time.Date(2026, 12, 13, 4, 11, 39, 123456000, time.UTC)
)

func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func labPath(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("queue labs require an ordinary owner")
	}
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	return filepath.Join(dir, "queue lab #1")
}

func start(t *testing.T, l Limits) (*Queue, string) {
	t.Helper()
	root := labPath(t)
	q, err := Init(bg, root, testOwner, l)
	check(t, err)
	q.now = func() time.Time { return instant }
	t.Cleanup(func() { check(t, q.Close()) })
	return q, root
}

func request(n int, k Kind, d string) Request {
	return Request{ID: fmt.Sprintf("%08x", n), Type: k, Domain: d + ".example.test", ReleaseID: "20261213-040409-a12b3c4"}
}

func enqueue(t *testing.T, q *Queue, n int, k Kind, d string) Job {
	t.Helper()
	r := request(n, k, d)
	got, err := q.Enqueue(bg, r)
	check(t, err)
	if got.Owner != testOwner || got.Request != r || got.StartedAt != nil || got.FinishedAt != nil || got.Status != Pending || got.Status.State() != "queued" {
		t.Fatalf("bad pending record: %+v", got)
	}
	return got
}

func claim(t *testing.T, q *Queue, want Job) Claim {
	t.Helper()
	c, err := q.Claim(bg)
	check(t, err)
	if c.Job.Request != want.Request || c.Job.Owner != want.Owner || c.Job.Status != Running || c.Job.StartedAt == nil || c.Job.FinishedAt != nil {
		t.Fatalf("claimed %+v want %+v", c.Job, want)
	}
	return c
}

func idle(t *testing.T, q *Queue) {
	t.Helper()
	if _, err := q.Claim(bg); err != ErrIdle {
		t.Fatalf("wanted no runnable jobs: %v", err)
	}
}

func TestStaticDispatchAndHistory(t *testing.T) {
	q, _ := start(t, Limits{})
	if q.limits != (Limits{2, 25}) {
		t.Fatal(q.limits)
	}
	a := enqueue(t, q, 8, Deploy, "a")
	a2 := enqueue(t, q, 1, Update, "a")
	b := enqueue(t, q, 12, Update, "b")
	rollback := enqueue(t, q, 4, Rollback, "c")
	c := enqueue(t, q, 5, Deploy, "c")
	ca := claim(t, q, a)
	cb := claim(t, q, b) // Skip the second build of A.
	idle(t, q)
	if _, err := q.Finish(bg, ca, Completed); err != ErrTransition {
		t.Fatal("completed before activation")
	}
	j, err := q.Cancel(bg, b.ID)
	check(t, err)
	if j.Status != Running || !j.CancelRequested {
		t.Fatal(j)
	}
	if _, err = q.BeginActivation(bg, cb); err != ErrTransition {
		t.Fatal("acknowledgement was bypassed")
	}
	j, err = q.Finish(bg, cb, Cancelled)
	check(t, err)
	if j.Status != Cancelled || j.StartedAt == nil || j.FinishedAt == nil {
		t.Fatal(j)
	}
	idle(t, q) // The exclusive rollback cannot be passed even though one slot is free.
	_, err = q.BeginActivation(bg, ca)
	check(t, err)
	if _, err = q.Cancel(bg, a.ID); err != ErrTransition {
		t.Fatal("cancelled after activation started")
	}
	j, err = q.Finish(bg, ca, Completed)
	check(t, err)
	if j.Status.State() != "succeeded" || j.Activating || j.FinishedAt == nil {
		t.Fatal(j)
	}
	if _, err = q.Finish(bg, ca, Failed); err != ErrTransition {
		t.Fatal("rewrote terminal outcome")
	}
	ca2 := claim(t, q, a2)
	idle(t, q)
	_, err = q.Finish(bg, ca2, Failed)
	check(t, err)
	cr := claim(t, q, rollback)
	if _, err = q.Cancel(bg, rollback.ID); err != ErrTransition {
		t.Fatal("cancelled running rollback")
	}
	idle(t, q)
	j, err = q.Cancel(bg, c.ID)
	check(t, err)
	if j.Status != Cancelled || j.StartedAt != nil || j.FinishedAt == nil {
		t.Fatal(j)
	}
	if _, err = q.Cancel(bg, c.ID); err != ErrTransition {
		t.Fatal("terminal cancellation")
	}
	_, err = q.BeginActivation(bg, cr)
	check(t, err)
	_, err = q.Finish(bg, cr, Completed)
	check(t, err)
	idle(t, q)
	got, err := q.List(bg, Filter{})
	check(t, err)
	var order []string
	for _, j := range got {
		if !j.CreatedAt.Equal(instant) || j.Owner != testOwner {
			t.Fatal("identity drift")
		}
		order = append(order, j.ID)
	}
	if !reflect.DeepEqual(order, []string{b.ID, a.ID, c.ID, rollback.ID, a2.ID}) {
		t.Fatal(order)
	}
	selected, err := q.List(bg, Filter{Domain: a.Domain, Status: Failed, Limit: 1})
	check(t, err)
	if len(selected) != 1 || selected[0].ID != a2.ID {
		t.Fatal(selected)
	}
	empty, err := q.List(bg, Filter{Status: Pending})
	check(t, err)
	if empty == nil || len(empty) != 0 {
		t.Fatal(empty)
	}
}

func TestLimitsAndScope(t *testing.T) {
	q, _ := start(t, Limits{MaxConcurrentBuilds: 1, QueueLimit: 1})
	a := enqueue(t, q, 1, Deploy, "a")
	if _, err := q.Enqueue(bg, request(1, Update, "b")); err != ErrDuplicate {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(bg, request(2, Update, "b")); err != ErrFull {
		t.Fatal(err)
	}
	c := claim(t, q, a)
	b := enqueue(t, q, 2, Update, "b")
	enqueue(t, q, 3, Rollback, "c") // This does not consume a build slot.
	idle(t, q)
	if _, err := q.Finish(bg, Claim{Job: a}, Failed); err != ErrTransition {
		t.Fatal("accepted fabricated ticket")
	}
	other, _ := start(t, Limits{})
	enqueue(t, other, 1, Update, "other")
	if _, err := other.Finish(bg, c, Failed); err != ErrTransition {
		t.Fatal("accepted another queue's ticket")
	}
	c.Job = b // A displayed record is never the receipt.
	got, err := q.Finish(bg, c, Failed)
	check(t, err)
	if got.Request != a.Request {
		t.Fatal("receipt changed targets")
	}
	claim(t, q, b)
}

func TestRestartMarksOnlyOrphans(t *testing.T) {
	q, root := start(t, Limits{MaxConcurrentBuilds: 2, QueueLimit: 3})
	done := enqueue(t, q, 1, Deploy, "a")
	terminal, err := q.Finish(bg, claim(t, q, done), Failed)
	check(t, err)
	running := enqueue(t, q, 2, Update, "a")
	ticket := claim(t, q, running)
	_, err = q.Cancel(bg, running.ID)
	check(t, err)
	pending := enqueue(t, q, 3, Rollback, "c")
	if _, err = Open(bg, root, testOwner); err != ErrLocked {
		t.Fatalf("competing manager: %v", err)
	}
	check(t, q.Close())
	if _, err = q.Get(bg, done.ID); err != ErrClosed {
		t.Fatal(err)
	}
	for _, wrong := range []Owner{{3, 8}, {2, 7}} {
		if _, err = Open(bg, root, wrong); err != ErrLab {
			t.Fatal("wrong ownership accepted")
		}
	}
	next, err := Open(bg, root, testOwner)
	check(t, err)
	defer next.Close()
	if next.limits != (Limits{2, 3}) {
		t.Fatal(next.limits)
	}
	if _, err = next.Finish(bg, ticket, Cancelled); err != ErrTransition {
		t.Fatal("stale receipt")
	}
	stable, err := next.Get(bg, done.ID)
	check(t, err)
	if !reflect.DeepEqual(stable, terminal) {
		t.Fatal("terminal row was changed")
	}
	for _, j := range []Job{running, pending} {
		got, err := next.Get(bg, j.ID)
		check(t, err)
		if got.Status != Failed || !got.Interrupted || got.CancelRequested || got.FinishedAt == nil ||
			(j.ID == running.ID) != (got.StartedAt != nil) {
			t.Fatal(got)
		}
	}
	idle(t, next)
	before, err := next.List(bg, Filter{})
	check(t, err)
	check(t, next.Close())
	again, err := Open(bg, root, testOwner)
	check(t, err)
	defer again.Close()
	after, err := again.List(bg, Filter{})
	check(t, err)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("startup rewrote terminal jobs")
	}
}

func raceN(n int, f func(int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() { defer wg.Done(); <-start; f(i) }()
	}
	close(start)
	wg.Wait()
}

func TestDoubleClaimAndFinish(t *testing.T) {
	q, _ := start(t, Limits{})
	const n = 24
	var errs [n]error
	winners := func(loser error) int {
		t.Helper()
		at := -1
		for i, err := range errs {
			if err == nil && at == -1 {
				at = i
				continue
			}
			if err != loser {
				t.Fatalf("unexpected concurrent result: %v", err)
			}
		}
		if at < 0 {
			t.Fatal("no commit")
		}
		return at
	}
	r := request(1, Deploy, "demo")
	raceN(n, func(i int) { _, errs[i] = q.Enqueue(bg, r) })
	winners(ErrDuplicate)
	var got [n]Claim
	raceN(n, func(i int) { got[i], errs[i] = q.Claim(bg) })
	c := got[winners(ErrIdle)]
	raceN(n, func(i int) { _, errs[i] = q.Finish(bg, c, Failed) })
	winners(ErrTransition)
}

func TestCancellationVersusActivation(t *testing.T) {
	q, _ := start(t, Limits{})
	for i := 1; i <= 16; i++ {
		c := claim(t, q, enqueue(t, q, i, Update, "demo"))
		var err1, err2 error
		raceN(2, func(n int) {
			if n == 0 {
				_, err1 = q.Cancel(bg, c.Job.ID)
			} else {
				_, err2 = q.BeginActivation(bg, c)
			}
		})
		var want Status
		switch {
		case err1 == nil && err2 == ErrTransition:
			want = Cancelled
		case err1 == ErrTransition && err2 == nil:
			want = Completed
		default:
			t.Fatalf("cancel=%v activate=%v", err1, err2)
		}
		got, err := q.Finish(bg, c, want)
		check(t, err)
		if got.Status != want {
			t.Fatal(got)
		}
	}
}

func TestClaimVersusCancellation(t *testing.T) {
	q, root := start(t, Limits{})
	if _, err := Init(bg, filepath.Join(root, "nested"), testOwner, Limits{}); err != ErrLab {
		t.Fatal("created a nested lab")
	}
	for i := 1; i <= 12; i++ {
		j := enqueue(t, q, i, Deploy, "demo")
		var receipt Claim
		var cancelled Job
		var claimErr, cancelErr error
		raceN(2, func(n int) {
			if n == 0 {
				receipt, claimErr = q.Claim(bg)
			} else {
				cancelled, cancelErr = q.Cancel(bg, j.ID)
			}
		})
		check(t, cancelErr)
		switch claimErr {
		case nil:
			if !cancelled.CancelRequested || cancelled.Status != Running {
				t.Fatal("missed running cancellation")
			}
			_, err := q.Finish(bg, receipt, Cancelled)
			check(t, err)
		case ErrIdle:
			if cancelled.Status != Cancelled || cancelled.StartedAt != nil {
				t.Fatal("waiting job started")
			}
		default:
			t.Fatal(claimErr)
		}
		got, err := q.Get(bg, j.ID)
		check(t, err)
		if got.Status != Cancelled {
			t.Fatal(got)
		}
		idle(t, q)
	}
}
