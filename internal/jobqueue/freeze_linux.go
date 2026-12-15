// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

// An immutable relation to the original review revision. Every job must have
// exactly one row, including settled jobs, with no unknown sequences on disk.
const epochDDL = `CREATE TABLE job_revisions (
    seq INTEGER PRIMARY KEY CHECK(seq BETWEEN 1 AND 4096) REFERENCES static_jobs(seq),
    revision INTEGER NOT NULL CHECK(revision>0 AND revision%2=1)
) STRICT`

var (
	ErrPolicyFrozen = errors.New("static deployments are on hold")
	ErrPolicyBusy   = errors.New("static activation awaiting reconciliation")
)

// InitFreezePaired creates an NJQ4 synthetic queue only. As with the v2
// paired APIs, the coordinator owns the workspace lease and all approvals.
// There is no migration/adoption path from an existing profile.
func InitFreezePaired(ctx context.Context, root string, owner Owner, p PairIdentity) (*Queue, error) {
	if !p.valid() {
		return nil, ErrInvalid
	}
	return openProfile(ctx, root, owner, Limits{MaxConcurrentBuilds: 1, QueueLimit: 1}, true, &p, true)
}

// OpenFreezePaired validates jobs, review epochs and any durable activation
// slot. Only the coordinator may explicitly recover after checking its peer.
func OpenFreezePaired(ctx context.Context, root string, owner Owner, domain string) (*Queue, error) {
	if !validDomain(domain) {
		return nil, ErrInvalid
	}
	return openProfile(ctx, root, owner, Limits{}, false, &PairIdentity{Domain: domain}, true)
}

func (q *Queue) verifyFreeze(ctx context.Context, tx *sql.Tx) error {
	state, err := readPolicyOnlyRow(ctx, tx)
	if err != nil {
		return err
	}
	if q.managed && state.Frozen {
		return ErrLab
	}
	var bad bool
	// Old terminal history is valid. A running stale job is allowed only
	// while it awaits cancellation, never at the activation barrier.
	if tx.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM static_jobs j LEFT JOIN job_revisions e ON e.seq=j.seq
        WHERE j.kind='rollback' OR e.seq IS NULL OR e.revision>?
        OR (j.status IN ('pending','running') AND j.cancelling=0 AND e.revision<>?)
    ) OR EXISTS(
        SELECT 1 FROM job_revisions e LEFT JOIN static_jobs j ON j.seq=e.seq WHERE j.seq IS NULL
    )`, state.Revision, state.Revision).Scan(&bad) != nil || bad {
		return ErrLab
	}
	return nil
}

// checkEpoch must share the transaction that admits, claims or reserves the
// switch. The expected revision came from a stage review, not a fresh lookup.
// In particular, a lift cannot make an old receipt or claim eligible again.
func (q *Queue) checkEpoch(ctx context.Context, tx *sql.Tx, id string, epoch int64) error {
	if epoch <= 0 {
		return ErrInvalid
	}
	s, err := readPolicyOnlyRow(ctx, tx)
	if err != nil {
		return err
	}
	if s.Frozen {
		return ErrPolicyFrozen
	}
	if s.Revision != epoch {
		return ErrPolicyStale
	}
	if id != "" {
		var actual int64
		if tx.QueryRowContext(ctx, `SELECT e.revision FROM static_jobs j JOIN job_revisions e
            ON e.seq=j.seq WHERE j.id=? AND j.domain=? AND j.kind!='rollback'`, id, q.pair.Domain).Scan(&actual) != nil {
			return ErrLab
		}
		if actual != epoch {
			return ErrPolicyStale
		}
	}
	return nil
}

func (q *Queue) requireNoSlot(ctx context.Context, tx *sql.Tx) error {
	_, occupied, err := q.readAttempt(ctx, tx)
	if err != nil {
		return err
	}
	if occupied {
		return ErrPolicyBusy
	}
	return nil
}

func (q *Queue) FreezeStatus(ctx context.Context) (PolicyState, error) {
	if !q.freeze {
		return PolicyState{}, ErrTransition
	}
	return transact(ctx, q, func(tx *sql.Tx) (PolicyState, error) {
		return readPolicyOnlyRow(ctx, tx)
	})
}

// ChangeFreeze never waits for the session mutex: it competes with the
// activation reservation under the same short ledger transaction. Once the
// slot exists, even a settled-but-uncleared switch wins that race. A failed
// commit is not permission to replay either the policy change or a job.
func (q *Queue) ChangeFreeze(ctx context.Context, change PolicyChange) (PolicyResult, error) {
	return q.changeFreeze(ctx, change, nil)
}

// beforeCommit is only used by offline, in-package rollback tests.
func (q *Queue) changeFreeze(ctx context.Context, change PolicyChange, beforeCommit func()) (PolicyResult, error) {
	if !q.freeze || q.recoveryOnly || q.managed {
		return PolicyResult{}, ErrTransition
	}
	if !change.valid() {
		return PolicyResult{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (PolicyResult, error) {
		current, err := readPolicyOnlyRow(ctx, tx)
		if err != nil {
			return PolicyResult{}, err
		}
		result, err := policyOnlyTransition(current, change)
		if err != nil || !result.Changed {
			return result, err
		}
		if err := q.requireNoSlot(ctx, tx); err != nil {
			return PolicyResult{}, err
		}
		if err := q.verifyFreeze(ctx, tx); err != nil {
			return PolicyResult{}, err
		}
		if q.timed() && result.Frozen {
			source, e := q.readTimed(ctx, tx)
			if e != nil {
				return PolicyResult{}, e
			}
			// A paused automatic lane needs one open-to-open revision
			// after a manual hold and lift to permit an explicit resume.
			if current.Revision > math.MaxInt64-4 && source.snapshot.Trigger == AutomaticTrigger &&
				source.snapshot.Target == PrimarySite && source.snapshot.Rollout == RolloutPaused {
				return PolicyResult{}, ErrPolicyExhausted
			}
		}
		changed, err := tx.ExecContext(ctx, `UPDATE protected_policy SET revision=?,frozen=?,reason=?
            WHERE id=1 AND revision=? AND frozen=? AND reason=?`,
			result.Revision, result.Frozen, result.Reason, current.Revision, current.Frozen, current.Reason)
		if err != nil {
			return PolicyResult{}, err
		}
		if n, e := changed.RowsAffected(); e != nil || n != 1 {
			return PolicyResult{}, ErrStore
		}
		if result.Frozen {
			if err = retireBeforeBarrier(ctx, tx, q.now().UnixMicro()); err != nil {
				return PolicyResult{}, err
			}
		}
		if observed, e := readPolicyOnlyRow(ctx, tx); e != nil || observed != result.PolicyState {
			return PolicyResult{}, ErrStore
		}
		if err := q.verifyFreeze(ctx, tx); err != nil {
			return PolicyResult{}, err
		}
		if beforeCommit != nil {
			beforeCommit()
		}
		return result, nil
	})
}

// EnqueueReviewed is restricted to fresh synthetic deploy and update reviews.
// Explicit rollback is not implemented on this profile, not subject to a hold.
func (q *Queue) EnqueueReviewed(ctx context.Context, r Request, epoch int64) (Job, error) {
	if !q.freeze || q.timed() || r.Type == Rollback {
		return Job{}, ErrTransition
	}
	return q.enqueue(ctx, r, epoch, 0)
}

func (q *Queue) ClaimReviewed(ctx context.Context, epoch int64) (Claim, error) {
	if !q.freeze {
		return Claim{}, ErrTransition
	}
	return q.claim(ctx, epoch)
}

func (q *Queue) BeginPairedReviewed(ctx context.Context, c Claim, expect Request, pins SwitchPins, epoch int64) (PairedAttempt, error) {
	if !q.freeze || expect.Type == Rollback {
		return PairedAttempt{}, ErrTransition
	}
	return q.beginPaired(ctx, c, expect, pins, epoch)
}
