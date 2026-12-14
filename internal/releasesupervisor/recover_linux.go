// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

const (
	recoveryMax       = 2
	firstBackoff      = time.Second
	secondBackoff     = 2 * time.Second
	recoveryIdle      = "idle"
	recoveryArmed     = "armed"
	recoveryScheduled = "scheduled"
	recoveryBlocked   = "blocked"
	recoveryFailed    = "failed"
	recoveryExhausted = "exhausted"
)

type exitWitness interface {
	exitDone() <-chan struct{}
	waitedExit() (confirmed, failed bool)
}

type recoveryTicket struct {
	id uint64
	at time.Time
}

type failurePolicy struct {
	now     func() time.Time
	phase   string
	used    int
	nonce   uint64
	pending recoveryTicket
}

func newFailurePolicy(now func() time.Time) *failurePolicy {
	return &failurePolicy{now: now, phase: recoveryIdle}
}

func (p *failurePolicy) locked() bool {
	return p.phase == recoveryBlocked || p.phase == recoveryFailed || p.phase == recoveryExhausted
}

func (p *failurePolicy) set(phase string) {
	p.phase = phase
	p.pending = recoveryTicket{}
}

func (p *failurePolicy) cancelPending() {
	if !p.locked() {
		p.set(recoveryIdle)
	}
}

func (p *failurePolicy) arm() {
	if p.locked() {
		return
	}
	if p.used == recoveryMax {
		p.set(recoveryExhausted)
		return
	}
	p.set(recoveryArmed)
}

func (p *failurePolicy) observeExit(abnormal bool) {
	if p.phase != recoveryArmed {
		return
	}
	if !abnormal {
		p.set(recoveryIdle)
		return
	}
	if p.used >= recoveryMax {
		p.set(recoveryExhausted)
		return
	}
	delay := firstBackoff
	if p.used == 1 {
		delay = secondBackoff
	}
	p.nonce++
	p.pending = recoveryTicket{id: p.nonce, at: p.now().Add(delay)}
	p.phase = recoveryScheduled
}

func (p *failurePolicy) due(ticket recoveryTicket) bool {
	return p.phase == recoveryScheduled && p.pending == ticket && !p.now().Before(ticket.at)
}

func (p *failurePolicy) charge(ticket recoveryTicket) bool {
	if p.used >= recoveryMax || !p.due(ticket) {
		return false
	}
	p.used++
	p.set(recoveryIdle)
	return true
}

func (p *failurePolicy) status() *recoveryStatus {
	return &recoveryStatus{State: p.phase, Used: p.used, Max: recoveryMax}
}

func queued(commands <-chan command) *command {
	select {
	case q := <-commands:
		return &q
	default:
		return nil
	}
}

// The sole actor calls this after the previous own child was reaped. Service
// an already queued frame again after preflight: its sequence is not trusted
// until step consumes it, and merely serving a status must not lose the timer.
func (a *actor) recoverDue(ctx context.Context, commands <-chan command, ticket recoveryTicket) (*command, error) {
	if ctx.Err() != nil || a.child != nil || !a.recovery.due(ticket) {
		return nil, nil
	}
	if q := queued(commands); q != nil {
		return q, nil
	}
	if a.instance == maxSequence {
		a.recovery.set(recoveryFailed)
		return nil, nil
	}
	size, checkErr := a.check(ctx)
	if q := queued(commands); q != nil {
		return q, nil
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	if checkErr != nil || size < 1 {
		a.recovery.set(recoveryBlocked)
		return nil, nil
	}
	var q *command
	ready, reason, err := a.startVerified(ctx, size, func() bool {
		q = queued(commands)
		return q == nil && ctx.Err() == nil && a.recovery.charge(ticket)
	})
	if q != nil {
		return q, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	switch {
	case err != nil:
		a.recovery.set(recoveryFailed)
	case ready:
		a.recovery.arm()
	case reason == "stale-pin":
		a.recovery.set(recoveryBlocked)
	default:
		a.recovery.set(recoveryFailed)
	}
	return nil, err
}

// waitRecovering performs no action; it only picks a ready observation. The
// ticket retains its monotonic deadline even when a queued command wins.
func (a *actor) waitRecovering(ctx context.Context, commands <-chan command) (*command, error) {
	if q := queued(commands); q != nil {
		return q, nil
	}
	var exit <-chan struct{}
	if w, ok := a.child.(exitWitness); ok {
		exit = w.exitDone()
	}
	ticket := a.recovery.pending
	var deadline <-chan time.Time
	if a.recovery.phase == recoveryScheduled {
		timer := time.NewTimer(ticket.at.Sub(a.recovery.now()))
		defer timer.Stop()
		deadline = timer.C
	}
	select {
	case <-ctx.Done():
		return nil, nil
	case q := <-commands:
		return &q, nil
	case <-exit:
		return nil, a.refresh()
	case <-deadline:
		return a.recoverDue(ctx, commands, ticket)
	}
}

// Only parsing and cancellation run off the locked spawning thread. In
// opted-in mode callers consume each receipt before sending another request;
// an overflowing mailbox is protocol loss, not an unbounded command queue.
func readRecoveryCommands(ctx context.Context, in *os.File, commands chan<- command, cancel context.CancelCauseFunc) {
	reader := bufio.NewReaderSize(in, commandSize)
	for ctx.Err() == nil {
		q, err := readCommand(reader, in)
		if err != nil {
			cancel(err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case commands <- q:
		default:
			cancel(ErrProtocol)
			return
		}
	}
}

func (a *actor) runRecovering(parent context.Context, in, reply *os.File) error {
	ctx, cancel := context.WithCancelCause(parent)
	commands := make(chan command, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		readRecoveryCommands(ctx, in, commands, cancel)
	}()
	defer func() {
		cancel(context.Canceled)
		_ = in.Close()
		<-readDone
		a.recovery.cancelPending()
	}()
	for ctx.Err() == nil {
		q, err := a.waitRecovering(ctx, commands)
		if err != nil {
			return err
		}
		if q == nil || ctx.Err() != nil {
			continue
		}
		ack, quit, err := a.step(ctx, *q)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			break
		}
		if ack.Result == "started" || ack.Result == "restarted" {
			// Only verified manual READY arms. If the receipt cannot be
			// delivered this loop ends before an exit can trigger retry.
			a.recovery.arm()
		}
		ack.Recovery = a.recovery.status()
		data, err := json.Marshal(ack)
		if err != nil || writeReceipt(ctx, reply, append(data, '\n')) != nil {
			if ctx.Err() != nil {
				break
			}
			return ErrProtocol
		}
		if quit {
			if ack.Result == "failed" {
				return ErrStop
			}
			return nil
		}
	}
	if parent.Err() != nil || errors.Is(context.Cause(ctx), io.EOF) {
		return nil
	}
	return ErrProtocol
}
