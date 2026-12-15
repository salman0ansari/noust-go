// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
)

const (
	managedHistoryLimit = 32
	managedActorBytes   = 64
)

var ErrScheduleUncertain = errors.New("schedule change uncertain; close and inspect the fixture")

// ScheduleFixture is a dedicated NJQ6 owner-private .test management lab.
// It exposes no workspace, job submission, release selection, or server.
// Its q is intentionally private, including the inert test rows.
type ScheduleFixture struct {
	mu        sync.Mutex
	q         *Queue
	uncertain bool
}

type ScheduleStatus struct {
	Revision int64
	Calendar freezeschedule.Calendar
	View     freezeschedule.Decision
}

type ScheduleChange struct {
	Revision int64
	Plan     freezeschedule.Plan
}

func InitScheduleFixture(ctx context.Context, root string, owner Owner, domain string, clock func() time.Time) (*ScheduleFixture, error) {
	if !validDomain(domain) || clock == nil {
		return nil, ErrInvalid
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, ErrStore
	}
	// Use the bounded internal ledger ABI, but assign a dedicated
	// synthetic non-peer identity. No real workspace key or root exists.
	gen := hex.EncodeToString(nonce[:])
	p := PairIdentity{Domain: domain, Generation: gen, Workspace: managedNoPeer(gen)}
	empty := freezeschedule.Calendar{Apps: []string{domain}, Rows: []freezeschedule.Freeze{}}
	seed, err := encodeManaged(empty, domain)
	if err != nil {
		return nil, err
	}
	q, err := openLedger(ctx, root, owner, Limits{MaxConcurrentBuilds: 1, QueueLimit: 1}, true, &p, true,
		&timedProfile{clock: clock, managed: true, seed: seed})
	if err != nil {
		return nil, err
	}
	return &ScheduleFixture{q: q}, nil
}

func managedNoPeer(generation string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("noust/schedule-fixture/no-peer/v6\x00"+generation)))
}

func OpenScheduleFixture(ctx context.Context, root string, owner Owner, domain string, clock func() time.Time) (*ScheduleFixture, error) {
	q, err := openTimedLedger(ctx, root, owner, domain, timedProfile{clock: clock, managed: true})
	if err != nil {
		return nil, err
	}
	return &ScheduleFixture{q: q}, nil
}

func (f *ScheduleFixture) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.q.Close()
}

// Inspect uses the supplied clock only for an observational view. It
// neither advances the guard watermark nor constructs an approval.
func (f *ScheduleFixture) Inspect(ctx context.Context, now time.Time) (ScheduleStatus, error) {
	if ctx == nil {
		return ScheduleStatus{}, ErrInvalid
	}
	return transact(ctx, f.q, func(tx *sql.Tx) (ScheduleStatus, error) {
		state, err := readPolicyOnlyRow(ctx, tx)
		if err != nil || state.Frozen {
			return ScheduleStatus{}, ErrLab
		}
		s, err := f.q.readTimed(ctx, tx)
		if err != nil {
			return ScheduleStatus{}, err
		}
		view, err := s.calendar.View(f.q.pair.Domain, now)
		if err != nil {
			return ScheduleStatus{}, ErrInvalid
		}
		return ScheduleStatus{Revision: state.Revision, Calendar: *s.calendar, View: view}, nil
	})
}

func encodeManaged(cal freezeschedule.Calendar, domain string) (string, error) {
	if len(cal.Apps) != 1 || cal.Apps[0] != domain || cal.Validate() != nil {
		return "", freezeschedule.ErrSnapshot
	}
	if len(cal.Rows) > managedHistoryLimit {
		return "", freezeschedule.ErrCapacity
	}
	for _, f := range cal.Rows {
		if f.CreatedBy != nil && len(*f.CreatedBy) > managedActorBytes || f.LiftedBy != nil && len(*f.LiftedBy) > managedActorBytes {
			return "", &freezeschedule.FieldError{Field: "by"}
		}
		// A fresh catalog contains only UTC times written by the planner.
		// No preexisting history or odd-offset JSON may be imported.
		if f.StartsAt.Location() != time.UTC || f.CreatedAt.Location() != time.UTC ||
			f.EndsAt != nil && f.EndsAt.Location() != time.UTC || f.LiftedAt != nil && f.LiftedAt.Location() != time.UTC {
			return "", freezeschedule.ErrSnapshot
		}
	}
	b, err := json.Marshal(cal)
	if err != nil || len(b) > maxTimedBytes {
		return "", freezeschedule.ErrCapacity
	}
	return string(b), nil
}

func decodeManaged(raw, domain string) (freezeschedule.Calendar, error) {
	var cal freezeschedule.Calendar
	if err := json.Unmarshal([]byte(raw), &cal); err != nil {
		return freezeschedule.Calendar{}, ErrLab
	}
	if encoded, err := encodeManaged(cal, domain); err != nil || encoded != raw {
		return freezeschedule.Calendar{}, ErrLab
	}
	return cal, nil
}

func (f *ScheduleFixture) Edit(ctx context.Context, expected int64, request freezeschedule.Change) (ScheduleChange, error) {
	if ctx == nil {
		return ScheduleChange{}, ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.uncertain {
		return ScheduleChange{}, ErrScheduleUncertain
	}
	q := f.q
	if q.recoveryOnly {
		return ScheduleChange{}, ErrTransition
	}
	var refusal error
	out, err := transact(ctx, q, func(tx *sql.Tx) (ScheduleChange, error) {
		if err := q.checkEpoch(ctx, tx, "", expected); err != nil {
			return ScheduleChange{}, err
		}
		if err := q.requireNoSlot(ctx, tx); err != nil {
			return ScheduleChange{}, err
		}
		s, err := q.readTimed(ctx, tx)
		if err != nil {
			return ScheduleChange{}, err
		}
		tick, err := q.tick(s.checked)
		if err != nil {
			return ScheduleChange{}, err
		}
		now := time.UnixMicro(tick).UTC()
		plan, err := s.calendar.PlanChange(request, now)
		if err != nil {
			refusal = err
			return ScheduleChange{}, ErrInvalid // read-only, no mutation committed
		}
		if !plan.Changed() {
			return ScheduleChange{Revision: expected, Plan: plan}, nil
		}
		if expected > math.MaxInt64-2 || !roomToLift(plan.Calendar, now, expected+2) {
			return ScheduleChange{}, ErrPolicyExhausted
		}
		raw, err := encodeManaged(plan.Calendar, q.pair.Domain)
		if err != nil {
			refusal = err
			return ScheduleChange{}, ErrInvalid
		}
		if err := q.verifyFreeze(ctx, tx); err != nil {
			return ScheduleChange{}, err
		}
		// The full history is the one authoritative policy payload; the
		// gate projection is always derived under the ledger lock.
		if err := q.saveTimed(ctx, tx, raw, s.checked, tick); err != nil {
			return ScheduleChange{}, err
		}
		r, err := tx.ExecContext(ctx, "UPDATE protected_policy SET revision=? WHERE id=1 AND revision=? AND frozen=0", expected+2, expected)
		if err != nil {
			return ScheduleChange{}, err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ScheduleChange{}, ErrStore
		}
		if err := retireBeforeBarrier(ctx, tx, tick); err != nil {
			return ScheduleChange{}, err
		}
		if err := q.verifyFreeze(ctx, tx); err != nil {
			return ScheduleChange{}, err
		}
		return ScheduleChange{Revision: expected + 2, Plan: plan}, nil
	})
	if err == ErrInvalid && refusal != nil {
		return ScheduleChange{}, refusal
	}
	if err == ErrStore || err == ErrLab {
		f.uncertain = true
		return ScheduleChange{}, errors.Join(ErrScheduleUncertain, err)
	}
	return out, err
}

// Near revision exhaustion preserve at least one possible lift per visible
// scope. A server-wide hold and the one .test app's hold are separate edits.
func roomToLift(cal freezeschedule.Calendar, now time.Time, revision int64) bool {
	left := (math.MaxInt64 - revision) / 2
	if left >= 2 {
		return true
	}
	v, err := cal.View(cal.Apps[0], now)
	if err != nil {
		return false
	}
	var server, app bool
	for i, state := range v.States {
		if state == freezeschedule.Active || state == freezeschedule.Scheduled {
			if cal.Rows[i].Domain == nil {
				server = true
			} else {
				app = true
			}
		}
	}
	var needed int64
	if server {
		needed++
	}
	if app {
		needed++
	}
	return left >= needed
}
