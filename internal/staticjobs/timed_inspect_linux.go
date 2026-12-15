// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
)

// ObservePolicy is an explicit-time read, not a guard sample or a permit.
func (s *TimedSession) ObservePolicy(ctx context.Context, at time.Time) (jobqueue.TimedObservation, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return jobqueue.TimedObservation{}, jobqueue.ErrClosed
	}
	if err := s.w.VerifyTimedPair(ctx); err != nil {
		return jobqueue.TimedObservation{}, err
	}
	return s.q.ObserveTimed(ctx, at)
}

// History returns bounded observations of the exact fixture's ledger.
func (s *TimedSession) History(ctx context.Context, limit int) ([]jobqueue.Job, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return nil, jobqueue.ErrClosed
	}
	if err := s.w.VerifyTimedPair(ctx); err != nil {
		return nil, err
	}
	jobs, err := s.q.List(ctx, jobqueue.Filter{Domain: s.f.Domain, Limit: limit})
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if j.Owner != s.f.Owner || j.Domain != s.f.Domain {
			return nil, ErrReconcile
		}
	}
	return jobs, nil
}
