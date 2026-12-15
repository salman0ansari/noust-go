// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
)

// RolloutResult records a trusted fixture policy edit, never a permit.
type RolloutResult struct {
	Revision int64
	Rollout  RolloutState
	Changed  bool
}

// ChangeTimedRollout is only for the coordinator of a synthetic
// automatic-primary lane. It cannot change the trigger, application,
// preview parent, or schedule. Manual and preview lanes never consult a
// mutable pause. The expected revision is shared with the manual hold.
func (q *Queue) ChangeTimedRollout(ctx context.Context, expected int64, next RolloutState) (RolloutResult, error) {
	if q == nil || !q.timed() || q.recoveryOnly || q.managed {
		return RolloutResult{}, ErrTransition
	}
	if ctx == nil || expected <= 0 || next != RolloutPaused && next != RolloutEnabled {
		return RolloutResult{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (RolloutResult, error) {
		if err := q.checkEpoch(ctx, tx, "", expected); err != nil {
			return RolloutResult{}, err
		}
		s, err := q.readTimed(ctx, tx)
		if err != nil {
			return RolloutResult{}, err
		}
		if s.snapshot.Target != PrimarySite || s.snapshot.Trigger != AutomaticTrigger {
			return RolloutResult{}, ErrTransition
		}
		if s.snapshot.Rollout == next {
			return RolloutResult{Revision: expected, Rollout: next}, nil
		}
		if err = q.requireNoSlot(ctx, tx); err != nil {
			return RolloutResult{}, err
		}
		if err = q.verifyFreeze(ctx, tx); err != nil {
			return RolloutResult{}, err
		}
		// Preserve open/held parity. Leave room for a future resume when
		// pausing, including if a manual hold/lift is requested meanwhile.
		if expected > math.MaxInt64-2 || next == RolloutPaused && expected > math.MaxInt64-4 {
			return RolloutResult{}, ErrPolicyExhausted
		}
		now, err := q.tick(s.checked)
		if err != nil {
			return RolloutResult{}, err
		}
		s.snapshot.Rollout = next
		body, err := json.Marshal(s.snapshot)
		if err != nil {
			return RolloutResult{}, ErrStore
		}
		if err = q.saveTimed(ctx, tx, string(body), s.checked, now); err != nil {
			return RolloutResult{}, err
		}
		result, err := tx.ExecContext(ctx, "UPDATE protected_policy SET revision=? WHERE id=1 AND revision=? AND frozen=0", expected+2, expected)
		if err != nil {
			return RolloutResult{}, err
		}
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			return RolloutResult{}, ErrStore
		}
		if next == RolloutPaused {
			if err = retireBeforeBarrier(ctx, tx, now); err != nil {
				return RolloutResult{}, err
			}
		}
		if err = q.verifyFreeze(ctx, tx); err != nil {
			return RolloutResult{}, err
		}
		return RolloutResult{Revision: expected + 2, Rollout: next, Changed: true}, nil
	})
}

// Outstanding approvals must not be reusable on either side of a hold.
func retireBeforeBarrier(ctx context.Context, tx *sql.Tx, at int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE static_jobs SET status='cancelled',finished=max(?,created)
                WHERE status='pending'`, at); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE static_jobs SET cancelling=1
                WHERE status='running' AND activating=0`)
	return err
}

// TimedPolicyStatus is a durable observation for inspection, never a
// decision about the current time. Revision is shared across both gates.
type TimedPolicyStatus struct {
	Manual  PolicyState
	Rollout RolloutState
	Target  TargetClass
	Trigger TriggerClass
}

// TimedStatus reads both policy components in one transaction even on a
// recovery-only handle. It does not advance the guard clock or grant work.
func (q *Queue) TimedStatus(ctx context.Context) (TimedPolicyStatus, error) {
	if q == nil || !q.timed() {
		return TimedPolicyStatus{}, ErrTransition
	}
	if ctx == nil {
		return TimedPolicyStatus{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (TimedPolicyStatus, error) {
		actual, err := readPolicyOnlyRow(ctx, tx)
		if err != nil {
			return TimedPolicyStatus{}, err
		}
		s, err := q.readTimed(ctx, tx)
		if err != nil {
			return TimedPolicyStatus{}, err
		}
		return TimedPolicyStatus{Manual: actual, Rollout: s.snapshot.Rollout, Target: s.snapshot.Target, Trigger: s.snapshot.Trigger}, nil
	})
}
