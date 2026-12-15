// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type exitedWorker struct {
	*testWorker
	done                chan struct{}
	confirmed, abnormal bool
}

func (c *exitedWorker) exitDone() <-chan struct{} { return c.done }
func (c *exitedWorker) waitedExit() (bool, bool) {
	if c.live {
		return false, false
	}
	return c.confirmed, c.abnormal
}

func TestRecoveryChargesExactLifetimeBudgetAfterRealExitSeam(t *testing.T) {
	now := time.Now()
	p := newFailurePolicy(func() time.Time { return now })
	var events []string
	launches, checks := 0, 0
	child := func(pid int) *exitedWorker {
		return &exitedWorker{
			testWorker: &testWorker{pid: pid, live: true, clean: true, reaped: true, events: &events},
			done:       make(chan struct{}), confirmed: true, abnormal: true,
		}
	}
	abort := func(w worker) {
		c := w.(*exitedWorker)
		c.live = false
		close(c.done)
	}
	a := actor{
		check:    func(context.Context) (int64, error) { checks++; return 19, nil },
		start:    func(context.Context, int64) (worker, error) { launches++; return child(100 + launches), nil },
		recovery: p, child: child(99), instance: 1,
	}
	ctx := context.Background()
	p.arm()
	for i, delay := range []time.Duration{time.Second, 2 * time.Second} {
		abort(a.child)
		if err := a.refresh(); err != nil || p.phase != recoveryScheduled || a.child != nil ||
			p.pending.at.Sub(now) != delay || p.used != i {
			t.Fatalf("failure %d did not schedule the exact prior-reaped delay: %v %+v", i, err, p.status())
		}
		ticket := p.pending
		now = now.Add(delay - time.Nanosecond)
		if q, err := a.recoverDue(ctx, nil, ticket); err != nil || q != nil || launches != i || checks != i*2 {
			t.Fatalf("retry %d began before its monotonic deadline", i)
		}
		now = now.Add(time.Nanosecond)
		if q, err := a.recoverDue(ctx, nil, ticket); err != nil || q != nil || launches != i+1 ||
			checks != (i+1)*2 || p.used != i+1 || a.child == nil || a.instance != uint64(i+2) {
			t.Fatalf("retry %d did not verify and charge once: %v %+v", i, err, p.status())
		}
		if _, err := a.recoverDue(ctx, nil, ticket); err != nil || launches != i+1 {
			t.Fatal("retired timer was replayed")
		}
	}
	if p.phase != recoveryExhausted {
		t.Fatal("successful final attempt incorrectly replenished budget")
	}
	abort(a.child)
	if err := a.refresh(); err != nil || p.phase != recoveryExhausted || a.child != nil ||
		p.pending != (recoveryTicket{}) || launches != 2 {
		t.Fatal("third failure queued another launch")
	}
	p.cancelPending()
	p.arm()
	if p.phase != recoveryExhausted || p.used != 2 {
		t.Fatal("manual action reset exhausted policy")
	}
}

func TestRecoveryProcessesQueuedControlBeforeForkWithoutLosingDueTimer(t *testing.T) {
	now := time.Now()
	p := newFailurePolicy(func() time.Time { return now })
	p.arm()
	p.observeExit(true)
	ticket := p.pending
	now = now.Add(firstBackoff)
	box := make(chan command, 1)
	ctx := context.Background()
	a := actor{
		recovery: p,
		check: func(context.Context) (int64, error) {
			// This in-order stop arrives during the real recovery anchor check.
			box <- command{2, "stop"}
			return 19, nil
		},
		start: func(context.Context, int64) (worker, error) {
			t.Fatal("forked despite pending in-order stop")
			return nil, nil
		},
	}
	for _, input := range []command{{1, "status"}, {9, "stop"}} {
		box <- input
		next, err := a.recoverDue(ctx, box, ticket)
		if err != nil || next == nil || *next != input {
			t.Fatal("queued control did not win timer arbitration")
		}
		ack, _, err := a.step(ctx, *next)
		if err != nil || (ack.Result != "status" && ack.Reason != "sequence") || !p.due(ticket) || p.used != 0 {
			t.Fatal("status or gapped stop canceled or charged the pending recovery")
		}
	}
	next, err := a.recoverDue(ctx, box, ticket)
	if err != nil || next == nil || *next != (command{2, "stop"}) {
		t.Fatal("control arriving during verification did not preempt fork")
	}
	ack, _, err := a.step(ctx, *next)
	if err != nil || ack.Result != "already-stopped" || p.phase != recoveryIdle || p.used != 0 {
		t.Fatal("explicit stop did not cancel eligibility")
	}
	if _, err := a.recoverDue(ctx, box, ticket); err != nil || p.due(ticket) {
		t.Fatal("canceled due ticket was rejuvenated")
	}
	p.arm()
	p.observeExit(true)
	ctx, stop := context.WithCancel(ctx)
	stop()
	if _, err := a.recoverDue(ctx, box, p.pending); err != nil || p.used != 0 {
		t.Fatal("canceled controller charged recovery")
	}
}

func TestRecoveryTerminalOnUnknownReapOrAnchorOrAutomaticStartFailure(t *testing.T) {
	for _, name := range []string{"unknown-reap", "stale-before-launch", "failed-start", "stale-after-ready", "clean-exit"} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			p := newFailurePolicy(func() time.Time { return now })
			p.arm()
			var events []string
			old := &exitedWorker{
				testWorker: &testWorker{pid: 99, reaped: true, events: &events},
				done:       make(chan struct{}), confirmed: name != "unknown-reap", abnormal: name != "clean-exit",
			}
			close(old.done)
			checks, launches := 0, 0
			a := actor{
				check: func(context.Context) (int64, error) {
					checks++
					if name == "stale-before-launch" || name == "stale-after-ready" && checks == 2 {
						return 0, ErrBoundary
					}
					return 19, nil
				},
				start: func(context.Context, int64) (worker, error) {
					launches++
					if name == "failed-start" {
						return nil, errStartup
					}
					return &exitedWorker{
						testWorker: &testWorker{pid: 100, live: true, clean: true, reaped: true, events: &events},
						confirmed:  true, done: make(chan struct{}),
					}, nil
				},
				recovery: p, child: old, instance: 1,
			}
			err := a.refresh()
			if name == "unknown-reap" {
				if !errors.Is(err, ErrStop) || p.pending != (recoveryTicket{}) || launches != 0 || a.child != old {
					t.Fatal("uncertain wait result was eligible for recovery")
				}
				return
			}
			if err != nil || a.child != nil {
				t.Fatalf("confirmed exit not observed: %v", err)
			}
			if name == "clean-exit" {
				if p.phase != recoveryIdle || launches != 0 || p.pending != (recoveryTicket{}) {
					t.Fatal("clean exit armed recovery")
				}
				return
			}
			now = now.Add(firstBackoff)
			ticket := p.pending
			if _, err := a.recoverDue(context.Background(), nil, ticket); err != nil || a.child != nil || a.instance != 1 {
				t.Fatalf("failed recovery reported a child: %v", err)
			}
			switch name {
			case "stale-before-launch":
				if p.phase != recoveryBlocked || p.used != 0 || launches != 0 {
					t.Fatal("stale preflight charged or launched a child")
				}
			case "stale-after-ready":
				if p.phase != recoveryBlocked || p.used != 1 || launches != 1 || len(events) != 1 || events[0] != "stop:100" {
					t.Fatal("unanchored provisional child not reaped and blocked")
				}
			case "failed-start":
				if p.phase != recoveryFailed || p.used != 1 || launches != 1 {
					t.Fatal("automatic launch failure was not terminal")
				}
			}
			p.arm()
			if !p.locked() {
				t.Fatal("manual READY unexpectedly rearmed terminal policy")
			}
		})
	}
}

func TestRecoveryDefaultReceiptIsByteIdentical(t *testing.T) {
	var a actor
	ack, _, err := a.step(context.Background(), command{1, "status"})
	wire, marshal := json.Marshal(ack)
	if err != nil || marshal != nil ||
		string(wire) != `{"seq":1,"op":"status","result":"status","state":"stopped","local_only":true,"instance":0}` {
		t.Fatalf("default receipt changed: %s %v %v", wire, err, marshal)
	}
	ack.Recovery = newFailurePolicy(time.Now).status()
	wire, marshal = json.Marshal(ack)
	if marshal != nil ||
		string(wire) != `{"seq":1,"op":"status","result":"status","state":"stopped","local_only":true,"instance":0,"recovery":{"state":"idle","used":0,"max":2}}` {
		t.Fatalf("unexpected opt-in extension: %s %v", wire, marshal)
	}
}

func TestRecoveryCancelDuringProvisionalLaunchReapsWithoutConfirming(t *testing.T) {
	now := time.Now()
	p := newFailurePolicy(func() time.Time { return now })
	p.arm()
	p.observeExit(true)
	now = now.Add(firstBackoff)
	ticket := p.pending
	ctx, cancel := context.WithCancel(context.Background())
	var events []string
	a := actor{
		recovery: p, instance: 1,
		check: func(ctx context.Context) (int64, error) { return 19, ctx.Err() },
		start: func(context.Context, int64) (worker, error) {
			cancel()
			return &exitedWorker{
				testWorker: &testWorker{pid: 100, live: true, clean: true, reaped: true, events: &events},
				confirmed:  true, done: make(chan struct{}),
			}, nil
		},
	}
	if q, err := a.recoverDue(ctx, nil, ticket); err != nil || q != nil ||
		a.child != nil || a.instance != 1 || p.used != 1 || len(events) != 1 || events[0] != "stop:100" {
		t.Fatalf("canceled provisional child survived or reported readiness: %v %v %+v", err, events, p.status())
	}
}

func TestRecoveryInstanceDoesNotWrap(t *testing.T) {
	now := time.Now()
	p := newFailurePolicy(func() time.Time { return now })
	p.arm()
	p.observeExit(true)
	now = now.Add(firstBackoff)
	a := actor{
		recovery: p, instance: maxSequence,
		check: func(context.Context) (int64, error) {
			t.Fatal("started authority check after the instance counter reached its limit")
			return 0, nil
		},
	}
	if _, err := a.recoverDue(context.Background(), nil, p.pending); err != nil ||
		p.phase != recoveryFailed || p.used != 0 || a.instance != maxSequence {
		t.Fatal("automatic recovery could wrap the instance counter")
	}
}
