// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"database/sql"
	"time"

	"github.com/salman0ansari/noust-go/internal/deployguard"
)

// TimedObservation evaluates the currently recorded fixture policy at an
// explicit moment. It is neither historical replay nor an approval.
type TimedObservation struct {
	At         time.Time            `json:"at"`
	Revision   int64                `json:"revision"`
	ManualHold bool                 `json:"manual_hold"`
	Decision   deployguard.Decision `json:"decision"`
}

func (v TimedSnapshot) decision(at time.Time) (deployguard.Decision, error) {
	return deployguard.Evaluate(deployguard.Input{
		Domain: v.Domain, Preview: v.Target == PreviewSite,
		Automatic: v.Trigger == AutomaticTrigger, Paused: v.Rollout == RolloutPaused,
		Now: at, Rows: v.Rows,
	})
}

// ObserveTimed reads the same validated policy as the transactional guard.
// It does not sample the injected clock, move the floor or retire any work.
func (q *Queue) ObserveTimed(ctx context.Context, at time.Time) (TimedObservation, error) {
	if q == nil || !q.timed() {
		return TimedObservation{}, ErrTransition
	}
	at = at.UTC()
	if ctx == nil || at.Year() < 1970 || at.Year() > 9999 || at.UnixMicro() <= 0 || at.Nanosecond()%1000 != 0 {
		return TimedObservation{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (TimedObservation, error) {
		p, err := readPolicyOnlyRow(ctx, tx)
		if err != nil {
			return TimedObservation{}, err
		}
		s, err := q.readTimed(ctx, tx)
		if err != nil {
			return TimedObservation{}, err
		}
		g, err := s.snapshot.decision(at)
		if err != nil {
			return TimedObservation{}, ErrLab
		}
		if p.Frozen {
			g = deployguard.Decision{Kind: deployguard.Frozen}
		}
		return TimedObservation{At: at, Revision: p.Revision, ManualHold: p.Frozen, Decision: g}, nil
	})
}
