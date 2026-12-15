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

func (s *TimedSession) seen(step string) {
	if s.observe != nil {
		s.observe(step)
	}
}

// Run never uses mutable source files or re-creates a review. Its last
// timed check is the durable reservation, not the later pointer rename.
func (s *TimedSession) Run(ctx context.Context, a TimedApproval) (Outcome, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return Outcome{}, err
	}
	if s.pending == nil {
		return Outcome{}, jobqueue.ErrIdle
	}
	r := *s.pending
	i := r.intent
	if !a.Approved || a.Intent != i {
		return Outcome{}, ErrApproval
	}
	claim, err := timedLedger(ctx, s, func() (jobqueue.Claim, error) {
		return s.q.ClaimReviewed(ctx, i.Revision)
	})
	if err != nil {
		if timedPolicyRefusal(err) {
			j, lookup := s.q.Get(ctx, i.Request.ID)
			if lookup == nil && j.Owner == i.Owner && j.Request == i.Request && j.Status == jobqueue.Cancelled {
				s.pending = nil
				return Outcome{Job: j}, errors.Join(ErrCancelled, err)
			}
			s.uncertain.Store(true)
			return Outcome{}, errors.Join(ErrReconcile, err)
		}
		return Outcome{}, err
	}
	s.pending = nil
	if claim.Job.Request != i.Request || claim.Job.Owner != i.Owner || claim.Job.Status != jobqueue.Running {
		s.uncertain.Store(true)
		return Outcome{}, ErrReconcile
	}
	s.seen("claimed")
	p, err := s.verifyReview(ctx, r)
	if err != nil {
		return s.finishBeforeTimedSlot(ctx, claim, err, false)
	}
	pins := jobqueue.SwitchPins{
		Before: p.Before, BeforeTree: p.BeforeTree, BeforeIndex: p.BeforeIndex,
		TargetTree: p.TargetTree, TargetIndex: p.TargetIndex,
	}
	slot, err := timedLedger(ctx, s, func() (jobqueue.PairedAttempt, error) {
		return s.q.BeginPairedReviewed(ctx, claim, i.Request, pins, i.Revision)
	})
	if err != nil {
		if !errors.Is(err, ErrReconcile) && (timedPolicyRefusal(err) || errors.Is(err, jobqueue.ErrTransition) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return s.finishBeforeTimedSlot(ctx, claim, err, true)
		}
		s.uncertain.Store(true)
		return Outcome{}, errors.Join(ErrReconcile, err)
	}
	if slot.Request != i.Request || slot.Pins != pins || slot.Epoch != i.Revision ||
		slot.Verdict != jobqueue.Running || slot.Job.Owner != i.Owner || !slot.Job.Activating {
		s.uncertain.Store(true)
		return Outcome{}, ErrReconcile
	}

	s.seen("barrier")
	if err := s.ready(ctx); err != nil {
		s.uncertain.Store(true)
		return Outcome{}, errors.Join(ErrReconcile, err)
	}
	p.Binding = slot.Tag
	verified, err := s.w.Switch(ctx, p, s.observe)
	if err != nil {
		s.uncertain.Store(true)
		return Outcome{}, errors.Join(ErrReconcile, err)
	}
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	out, err := s.resolve(done, slot, false)
	if err != nil || out.Job.Status != jobqueue.Completed || out.Proof != verified {
		s.uncertain.Store(true)
		return Outcome{Job: out.Job, Proof: verified}, ErrReconcile
	}
	return out, nil
}

func timedPolicyRefusal(err error) bool {
	return errors.Is(err, jobqueue.ErrPolicyFrozen) || errors.Is(err, jobqueue.ErrPolicyPaused) ||
		errors.Is(err, jobqueue.ErrPolicyStale)
}

// A confirmed pre-slot failure/cancellation may finish the original claim.
// An uncertain commit or any existing slot is not eligible here.
func (s *TimedSession) finishBeforeTimedSlot(ctx context.Context, claim jobqueue.Claim, cause error, requireCancellation bool) (Outcome, error) {
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	job, err := timedLedger(done, s, func() (jobqueue.Job, error) {
		_, occupied, err := s.q.Attempt(done)
		if err != nil || occupied {
			return jobqueue.Job{}, errors.Join(ErrReconcile, err)
		}
		j, err := s.q.Get(done, claim.Job.ID)
		if err != nil || j.Owner != claim.Job.Owner || j.Request != claim.Job.Request ||
			j.Status != jobqueue.Running || j.Activating || requireCancellation && !j.CancelRequested && ctx.Err() == nil {
			return jobqueue.Job{}, errors.Join(ErrReconcile, err)
		}
		if ctx.Err() != nil && !j.CancelRequested {
			if _, err := s.q.Cancel(done, j.ID); err != nil {
				return jobqueue.Job{}, errors.Join(ErrReconcile, err)
			}
		}
		return s.q.Finish(done, claim, jobqueue.Failed)
	})
	if err != nil {
		s.uncertain.Store(true)
		return Outcome{}, errors.Join(ErrReconcile, cause, err)
	}
	if job.Status == jobqueue.Cancelled {
		return Outcome{Job: job}, errors.Join(ErrCancelled, cause)
	}
	return Outcome{Job: job}, cause
}

// resolve correlates only the recorded slot and its exact peer evidence.
// It never re-evaluates guard time or calls the fresh switch operation.
func (s *TimedSession) resolve(ctx context.Context, slot jobqueue.PairedAttempt, restarted bool) (Outcome, error) {
	if restarted != s.recovery {
		return Outcome{}, ErrReconcile
	}
	p := release.PairSwitch{
		Binding: slot.Tag, Before: slot.Pins.Before, BeforeTree: slot.Pins.BeforeTree, BeforeIndex: slot.Pins.BeforeIndex,
		Target: slot.Request.ReleaseID, TargetTree: slot.Pins.TargetTree, TargetIndex: slot.Pins.TargetIndex,
	}
	var terminal string
	if slot.Verdict != jobqueue.Running {
		terminal = string(slot.Verdict)
	}
	outcome, proof, err := s.w.Reconcile(ctx, p, terminal)
	if err != nil {
		return Outcome{}, ErrReconcile
	}
	verdict := jobqueue.Status(outcome)
	if !restarted && verdict != jobqueue.Completed {
		return Outcome{}, ErrReconcile
	}
	j, err := s.q.SettlePaired(ctx, slot, verdict, restarted && verdict == jobqueue.Failed)
	if err != nil {
		return Outcome{Proof: proof}, ErrReconcile
	}
	s.seen("terminal")
	if err := s.w.Ack(ctx, p, outcome); err != nil {
		return Outcome{Job: j, Proof: proof}, ErrReconcile
	}
	s.seen("acked")
	if err := s.q.ClearPaired(ctx, slot, verdict); err != nil {
		return Outcome{Job: j, Proof: proof}, ErrReconcile
	}
	return Outcome{Job: j, Proof: proof}, nil
}
