// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"errors"
	"testing"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

// Tests split the private synchronous steps to inject deterministic operation
// boundaries. These are the real ledger and switch; no production callbacks.
func TestCancelBeforeActivation(t *testing.T) {
	for _, when := range []string{"pending", "preclaim-context", "running", "running-context"} {
		t.Run(when, func(t *testing.T) {
			l := newLab(t)
			s := l.session
			stage := l.stage(t, "first")
			a := l.approve(t, "00000001", stage)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			switch when {
			case "pending", "preclaim-context":
				if when == "preclaim-context" {
					cancel()
					if _, err := s.Run(ctx, a); !errors.Is(err, context.Canceled) {
						t.Fatal("claimed despite expired context")
					}
				}
				j, err := s.Cancel(bg, a.Request.ID)
				must(t, err)
				if j.Status != jobqueue.Cancelled || j.StartedAt != nil {
					t.Fatal("pending cancellation")
				}
				if _, err := s.Run(bg, a); err != ErrCancelled {
					t.Fatal("cancelled job executed")
				}
			case "running", "running-context":
				held, err := s.claim(ctx, a)
				must(t, err)
				if when == "running-context" {
					cancel()
				} else {
					j, err := s.Cancel(ctx, a.Request.ID)
					must(t, err)
					if !j.CancelRequested || j.Status != jobqueue.Running {
						t.Fatal("missing cancellation request")
					}
				}
				o, err := s.activate(ctx, held)
				if !errors.Is(err, ErrCancelled) {
					t.Fatalf("missing cancellation acknowledgement: %v", err)
				}
				if when == "running-context" && !errors.Is(err, context.Canceled) {
					t.Fatal("lost caller cancellation")
				}
				l.require(t, o, a, jobqueue.Cancelled)
			}
			if _, err := s.Submit(bg, "00000002", stage, l.admit); err != jobqueue.ErrDuplicate {
				t.Fatal("reused cancelled receipt")
			}
			if _, err := s.Run(bg, a); err != jobqueue.ErrIdle {
				t.Fatal("claimed twice")
			}
			l.current(t, "")
		})
	}
}

func TestActivationWinsCancellation(t *testing.T) {
	l := newLab(t)
	s := l.session
	stage := l.stage(t, "first")
	a := l.approve(t, "00000001", stage)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	held, err := s.claim(ctx, a)
	must(t, err)
	must(t, s.verify(ctx, held.review))
	_, err = s.queue.BeginActivation(ctx, held.claim)
	must(t, err)
	if _, err := s.Cancel(ctx, a.Request.ID); err != jobqueue.ErrTransition {
		t.Fatal("late cancellation won")
	}
	proof, err := l.Workspace.ActivateReviewed(ctx, stage)
	must(t, err)
	cancel() // the release committed before the reporting context expired
	o, err := s.finish(ctx, held, proof, nil)
	must(t, err)
	l.require(t, o, a, jobqueue.Completed)
}

func TestCancelRacesActivation(t *testing.T) {
	l := newLab(t)
	s := l.session
	a := l.approve(t, "00000001", l.stage(t, "first"))
	held, err := s.claim(bg, a)
	must(t, err)
	result := make(chan error, 1)
	go func() { _, err := s.Cancel(bg, a.Request.ID); result <- err }()
	o, runErr := s.activate(bg, held)
	switch err := <-result; err {
	case nil:
		if !errors.Is(runErr, ErrCancelled) {
			t.Fatalf("cancel won but activation did not stop: %v", runErr)
		}
		l.require(t, o, a, jobqueue.Cancelled)
		l.current(t, "")
	case jobqueue.ErrTransition:
		must(t, runErr)
		l.require(t, o, a, jobqueue.Completed)
	default:
		t.Fatal(err)
	}
}

func TestRunningRollbackCancellationRules(t *testing.T) {
	l := newLab(t)
	s := l.session
	first := l.stage(t, "first")
	l.run(t, l.approve(t, "00000001", first))
	second := l.stage(t, "second")
	l.run(t, l.approve(t, "00000002", second))
	row, err := s.SubmitRollback(bg, "00000003", second.ID, first.ID, l.admit)
	must(t, err)
	a := Approval{true, l.Owner, row.Request, second.ID, firstDigest}
	held, err := s.claim(bg, a)
	must(t, err)
	if _, err := s.Cancel(bg, row.ID); err != jobqueue.ErrTransition {
		t.Fatal("running rollback cancellation allowed")
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	o, err := s.activate(ctx, held)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected rollback error: %v", err)
	}
	l.require(t, o, a, jobqueue.Failed)
	l.current(t, second.ID)
}

func TestInterruptedRunCannotReplay(t *testing.T) {
	for _, at := range []string{"pending", "claimed", "barrier", "switched", "finish-failure"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			s := l.session
			stage := l.stage(t, "first")
			a := l.approve(t, "00000001", stage)
			var selected string
			if at != "pending" {
				held, err := s.claim(bg, a)
				must(t, err)
				if at != "claimed" {
					_, err = s.queue.BeginActivation(bg, held.claim)
					must(t, err)
					if at != "barrier" {
						proof, err := l.Workspace.ActivateReviewed(bg, stage)
						must(t, err)
						selected = stage.ID
						if at == "finish-failure" {
							// Inject a lost ledger immediately after the real switch.
							must(t, s.queue.Close())
							o, err := s.finish(bg, held, proof, nil)
							if !errors.Is(err, ErrReconcile) || o.Proof != proof || o.Job.Status != "" {
								t.Fatalf("hid split outcome: %+v %v", o, err)
							}
							if _, err := s.Run(bg, a); err != ErrReconcile {
								t.Fatal("retried after ambiguous finish")
							}
						}
					}
				}
			}
			must(t, s.Close())
			reopened, err := Open(bg, l.Fixture)
			must(t, err)
			defer reopened.Close()
			j, err := reopened.Get(bg, a.Request.ID)
			must(t, err)
			if j.Status != jobqueue.Failed || !j.Interrupted || j.Activating || j.CancelRequested {
				t.Fatalf("wrong interrupted row: %+v", j)
			}
			if _, err := reopened.Run(bg, a); err != jobqueue.ErrIdle {
				t.Fatal("replayed interrupted work")
			}
			if _, err := reopened.Submit(bg, a.Request.ID, stage, l.admit); err != jobqueue.ErrDuplicate {
				t.Fatal("reused interrupted ID")
			}
			l.current(t, selected)
		})
	}
}

func TestFailureBeforeBarrierDoesNotSwitch(t *testing.T) {
	l := newLab(t)
	s := l.session
	a := l.approve(t, "00000001", l.stage(t, "first"))
	held, err := s.claim(bg, a)
	must(t, err)
	must(t, s.queue.Close())
	o, err := s.activate(bg, held)
	if !errors.Is(err, ErrReconcile) || o.Job.Status != "" || o.Proof != (release.Proof{}) {
		t.Fatalf("reported unconfirmed transition: %+v %v", o, err)
	}
	l.current(t, "")
}
