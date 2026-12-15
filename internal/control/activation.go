// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package control

import (
	"context"
	"errors"
	"time"
)

// Site must already be bound to one authorized, ordinary static site on
// the directory layout. Acquire is exclusive and must not queue a second
// writer: return ErrBusy instead. No untrusted app name is passed through.
type Site interface {
	Acquire(context.Context) (Lease, error)
}

// Lease owns one application's lock until Release. Select compares the
// expected selection before changing it atomically; failure means it did
// not publish. A stale selection must never be overwritten during recovery.
// Probe must judge the specified selection, not merely the presence of any
// page. A negative verdict and a failed observation are different outcomes.
type Lease interface {
	Inspect(context.Context) (Inventory, error)
	Select(ctx context.Context, expected, next ReleaseID) error
	Probe(context.Context, ReleaseID) (bool, error)
	Journal
	Release()
}

// Journal records best-effort, app-scoped facts only. MarkActive must
// supersede the former active row and activate the target atomically.
// MarkPreviousSuccess skips the open attempt and uses the site's own
// retention policy. A missing earlier success is not an error.
type Journal interface {
	Begin(context.Context, Plan) (int64, error)
	InsertLegacy(context.Context, ReleaseID) error
	MarkActive(context.Context, ReleaseID) error
	SetStatus(context.Context, ReleaseID, ReleaseStatus) error
	PauseAfterRollback(context.Context) error
	MarkPreviousSuccess(ctx context.Context, excluding int64) error
	Finish(ctx context.Context, attempt int64, outcome Outcome) error
}

// Outcome reflects the source recorder: cancellation is a failure with
// a cancellation marker, never another successful deployment.
type Outcome struct {
	Success   bool
	Cancelled bool
}

type State string

const (
	Refused         State = "refused"
	Unchanged       State = "unchanged"
	Applied         State = "applied"
	NotPublished    State = "not_published"
	Restored        State = "restored"
	NeedsInspection State = "needs_inspection"
)

type Result struct {
	Plan    Plan
	State   State
	Attempt int64 // Zero if no recording opened.
	// Metadata disagreement must not cause a second release switch.
	RecordingIncomplete bool
}

var (
	ErrBusy        = errors.New("application already locked")
	ErrUnavailable = errors.New("static site unavailable")
	ErrPublish     = errors.New("could not select release")
	ErrUnhealthy   = errors.New("selected release failed its static health gate")
	ErrProbe       = errors.New("could not judge selected release")
	ErrRestore     = errors.New("could not reselect previous release")
	ErrFallback    = errors.New("previous release health not established")
)

// Run performs an existing static release activation under a single lease.
// No effect accepts executable text, paths, ports or URLs. A successful gate
// is the commit point: once accepted, cancellation must not undo publication.
func Run(ctx context.Context, site Site, request Request) (res Result, err error) {
	res.State = Refused
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := validateRequest(request); err != nil {
		return res, err
	}
	if site == nil {
		return res, ErrUnavailable
	}
	lease, err := site.Acquire(ctx)
	if err != nil || lease == nil {
		if errors.Is(err, ErrBusy) {
			return res, ErrBusy
		}
		return res, safeError(ctx, err, ErrUnavailable)
	}
	defer lease.Release()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	inventory, err := lease.Inspect(ctx)
	if err != nil {
		return res, safeError(ctx, err, ErrInventory)
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	plan, err := Decide(inventory, request)
	if err != nil {
		return res, err
	}
	res.Plan = plan
	if plan.Operation == NoChange {
		res.State = Unchanged
		return res, nil
	}

	res.State = NotPublished
	attempt, beginErr := lease.Begin(ctx, plan)
	if beginErr != nil || attempt <= 0 {
		res.RecordingIncomplete = true
	} else {
		res.Attempt = attempt
		defer func() {
			cleanup, done := finalizeContext(ctx)
			defer done()
			outcome := Outcome{Success: res.State == Applied, Cancelled: isCancelled(err)}
			if lease.Finish(cleanup, attempt, outcome) != nil {
				res.RecordingIncomplete = true
			}
		}()
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := lease.Select(ctx, plan.Previous, plan.Target); err != nil {
		return res, safeError(ctx, err, ErrPublish)
	}
	res.State = NeedsInspection
	if err := ctx.Err(); err != nil {
		failure := recoverPrevious(ctx, lease, &res, err)
		return res, failure
	}
	healthy, probeErr := lease.Probe(ctx, plan.Target)
	if ctx.Err() != nil || isCancelled(probeErr) {
		err = recoverPrevious(ctx, lease, &res, safeError(ctx, probeErr, ErrProbe))
		return res, err
	}
	if probeErr != nil {
		// A failed observation is not evidence that the target is broken.
		// As in _activate_release, do not mark it failed on a probe exception.
		return res, ErrProbe
	}
	if !healthy {
		final, done := finalizeContext(ctx)
		if lease.SetStatus(final, plan.Target, Failed) != nil {
			res.RecordingIncomplete = true
		}
		done()
		err = recoverPrevious(ctx, lease, &res, ErrUnhealthy)
		return res, err
	}
	res.State = Applied
	final, done := finalizeContext(ctx)
	defer done()
	if recordActive(final, lease, plan) != nil {
		res.RecordingIncomplete = true
	}
	if plan.Operation == Rollback {
		if lease.PauseAfterRollback(final) != nil || lease.MarkPreviousSuccess(final, res.Attempt) != nil {
			res.RecordingIncomplete = true
		}
	}
	return res, nil
}

func recordActive(ctx context.Context, j Journal, p Plan) error {
	if p.Legacy {
		if err := j.InsertLegacy(ctx, p.Target); err != nil {
			return err
		}
	}
	if err := j.MarkActive(ctx, p.Target); err != nil {
		return err
	}
	if p.Operation == Rollback {
		return j.SetStatus(ctx, p.Previous, RolledBack)
	}
	return nil
}

// A failed attempt stays failed even if the fallback is healthy. Report
// Restored only after a second selection AND a positive fallback verdict.
func recoverPrevious(ctx context.Context, lease Lease, r *Result, reason error) error {
	if r.Plan.Previous == "" {
		return reason
	}
	final, done := finalizeContext(ctx)
	defer done()
	if err := lease.Select(final, r.Plan.Target, r.Plan.Previous); err != nil {
		return errors.Join(reason, ErrRestore)
	}
	if ok, err := lease.Probe(final, r.Plan.Previous); err != nil || !ok {
		return errors.Join(reason, ErrFallback)
	}
	r.State = Restored
	return reason
}

func finalizeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func isCancelled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// Adapter errors might contain paths, logs or credentials. Keep only a
// stable category and the canonical cancellation error, not its cause.
func safeError(ctx context.Context, err, fallback error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return fallback
}
