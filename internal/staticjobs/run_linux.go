// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"errors"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

// A claimed attempt never crosses the session boundary. In particular, the
// mutable display copy on a caller-provided jobqueue.Claim is not authority.
type attempt struct {
	review
	claim jobqueue.Claim
}

func (s *Session) claim(ctx context.Context, a Approval) (attempt, error) {
	if s.stopped != nil {
		return attempt{}, s.stopped
	}
	r := s.pending
	if r == nil {
		return attempt{}, jobqueue.ErrIdle
	}
	if !a.Approved || a.Owner != s.fixture.Owner || a.Request != r.request ||
		a.ExpectedCurrent != r.expected || a.SHA256 != r.digest {
		return attempt{}, ErrApproval
	}
	j, err := s.Get(ctx, r.request.ID)
	if err != nil {
		return attempt{}, err
	}
	if j.Status == jobqueue.Cancelled {
		s.pending = nil
		return attempt{}, ErrCancelled
	}
	if j.Request != r.request || j.Status != jobqueue.Pending {
		return attempt{}, jobqueue.ErrTransition
	}
	// Open failed all orphans; this handle is exclusive and admits one
	// review at a time. Claim can never intentionally dequeue another app.
	c, err := s.queue.Claim(ctx)
	if err != nil {
		if errors.Is(err, jobqueue.ErrIdle) {
			if j, readErr := s.Get(ctx, r.request.ID); readErr == nil && j.Status == jobqueue.Cancelled {
				s.pending = nil
				return attempt{}, ErrCancelled
			}
		}
		return attempt{}, err
	}
	s.pending = nil
	return attempt{review: *r, claim: c}, nil
}

// Run consumes exactly one matching, freshly approved review. A denied
// attempt never claims: only a new, complete decision can proceed. Use
// Cancel to retire the pending job. There is no polling or automatic retry.
func (s *Session) Run(ctx context.Context, a Approval) (Outcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.claim(ctx, a)
	if err != nil {
		return Outcome{}, err
	}
	if s.paired != nil {
		return s.activatePaired(ctx, t)
	}
	return s.activate(ctx, t)
}

func (s *Session) activate(ctx context.Context, t attempt) (Outcome, error) {
	j := t.claim.Job
	if j.Owner != s.fixture.Owner || j.Request != t.request || j.Status != jobqueue.Running ||
		j.Activating || j.CancelRequested {
		return s.finish(ctx, t, release.Proof{}, jobqueue.ErrTransition)
	}
	if err := s.verify(ctx, t.review); err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	if err := ctx.Err(); err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	// BeginActivation conditionally checks the real receipt and the latest
	// cancellation bit in one ledger transaction, not the copy above.
	active, err := s.queue.BeginActivation(ctx, t.claim)
	if err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	if active.Owner != s.fixture.Owner || active.Request != t.request || !active.Activating {
		return s.finish(ctx, t, release.Proof{}, jobqueue.ErrTransition)
	}
	var proof release.Proof
	w := s.fixture.Workspace
	switch t.request.Type {
	case jobqueue.Deploy, jobqueue.Update:
		proof, err = w.ActivateReviewed(ctx, t.stage)
	case jobqueue.Rollback:
		proof, err = w.Rollback(ctx, t.expected, t.request.ReleaseID)
	default:
		err = jobqueue.ErrInvalid
	}
	return s.finish(ctx, t, proof, err)
}

// finish is the only detached step. Once a switch succeeds the operator's
// context may have expired, but its observed success must not become a
// cancellation. A second failure here is NOT permission to repeat a switch.
func (s *Session) finish(ctx context.Context, t attempt, p release.Proof, cause error) (Outcome, error) {
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if cause == nil && (!p.Changed || p.Current != t.request.ReleaseID || p.Previous != t.expected ||
		p.SHA256 != t.digest || p.IndexSHA256 != t.index) {
		cause = ErrReconcile
	}
	status := jobqueue.Completed
	if cause != nil {
		status = jobqueue.Failed
		// Explicit cancellation can win only before the activation barrier,
		// and only a build can acknowledge a running cancellation. An interrupted
		// rollback or a failure after the barrier is a failed operation.
		if ctx.Err() != nil && t.request.Type != jobqueue.Rollback {
			_, _ = s.queue.Cancel(done, t.request.ID)
			cause = errors.Join(ctx.Err(), cause)
		}
		current, err := s.queue.Get(done, t.request.ID)
		if err != nil {
			s.stopped = ErrReconcile
			return Outcome{Proof: p}, errors.Join(ErrReconcile, cause, err)
		}
		if current.CancelRequested && !current.Activating {
			status = jobqueue.Cancelled
			cause = errors.Join(ErrCancelled, cause)
		}
		if errors.Is(cause, ErrReconcile) || errors.Is(cause, release.ErrSwitch) {
			s.stopped = ErrReconcile
			cause = errors.Join(ErrReconcile, cause)
		}
	}
	terminal, err := s.queue.Finish(done, t.claim, status)
	if err != nil {
		s.stopped = ErrReconcile
		return Outcome{Proof: p}, errors.Join(ErrReconcile, cause, err)
	}
	if status == jobqueue.Completed {
		s.succeeded[p.Current] = p
	}
	return Outcome{Job: terminal, Proof: p}, cause
}
