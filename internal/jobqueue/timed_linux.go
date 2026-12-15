// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/salman0ansari/noust-go/internal/deployguard"
	"github.com/salman0ansari/noust-go/internal/freezeschedule"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

// TimedSnapshot configures the new, inert, single-trigger NJQ5 fixture.
// The owner supplies a complete trusted snapshot at initialization.
// A job cannot select a manual or preview exemption for itself.
type TimedSnapshot struct {
	Domain        string
	Target        TargetClass
	PreviewParent string
	Trigger       TriggerClass
	Rollout       RolloutState
	Rows          []freezeschedule.Row
}

type TargetClass string
type TriggerClass string
type RolloutState string

const (
	PrimarySite      TargetClass  = "primary"
	PreviewSite      TargetClass  = "preview"
	ManualTrigger    TriggerClass = "manual"
	AutomaticTrigger TriggerClass = "automatic"
	RolloutEnabled   RolloutState = "enabled"
	RolloutPaused    RolloutState = "paused"
	maxTimedRows                  = 256
	maxTimedBytes                 = 131072
)

var ErrPolicyPaused = errors.New("automatic deployments are paused")

// Keep the whole bounded source, its integrity binding, and the last
// accepted clock reading in the same rollback journal as the queue.
const timedDDL = `CREATE TABLE timed_fixture (
    id INTEGER PRIMARY KEY CHECK(id=1),
    snapshot TEXT NOT NULL CHECK(length(CAST(snapshot AS BLOB)) BETWEEN 2 AND 131072),
    checked INTEGER NOT NULL CHECK(checked>0),
    digest BLOB NOT NULL CHECK(length(digest)=32)
) STRICT`

type timedProfile struct {
	clock   func() time.Time
	seed    string
	managed bool
	parent  protectedpath.ParentPin
}

func (q *Queue) timed() bool { return q.timedClock != nil }

// Detached row matching is deliberately case-sensitive. Accept mixed
// ASCII case for a sample row but never normalize its decision scope.
func validTimedScope(domain string) bool {
	for _, c := range domain {
		if c > 127 {
			return false
		}
	}
	return validDomain(strings.ToLower(domain))
}

func (s TimedSnapshot) valid(domain string) bool {
	if s.Domain != domain || !validDomain(domain) ||
		s.Trigger != ManualTrigger && s.Trigger != AutomaticTrigger ||
		s.Rollout != RolloutEnabled && s.Rollout != RolloutPaused ||
		s.Target != PrimarySite && s.Target != PreviewSite ||
		s.Target == PrimarySite && s.PreviewParent != "" ||
		s.Target == PreviewSite && (!validDomain(s.PreviewParent) || s.PreviewParent == domain) ||
		s.Rows == nil || len(s.Rows) > maxTimedRows {
		return false
	}
	for _, r := range s.Rows {
		if r.Domain != nil && !validTimedScope(*r.Domain) {
			return false
		}
	}
	// Validate the complete snapshot even for a preview. Year one is a
	// valid typed start, not a sentinel for a missing column.
	_, err := freezeschedule.Evaluate(s.Rows, domain, time.Unix(0, 0))
	return err == nil
}

// Validate checks the same complete snapshot accepted at initialization,
// without sampling the guard clock or creating either half of a fixture.
func (s TimedSnapshot) Validate() error {
	_, err := timedSeed(s, s.Domain)
	return err
}

func timedSeed(snapshot TimedSnapshot, domain string) (string, error) {
	if !snapshot.valid(domain) {
		return "", ErrInvalid
	}
	// JSON time offsets have minute precision. Normalize a detached
	// copy first so an offset with seconds cannot move a gate boundary.
	rows := make([]freezeschedule.Row, len(snapshot.Rows))
	for i, r := range snapshot.Rows {
		r.StartsAt = r.StartsAt.UTC()
		if r.EndsAt != nil {
			v := r.EndsAt.UTC()
			r.EndsAt = &v
		}
		if r.LiftedAt != nil {
			v := r.LiftedAt.UTC()
			r.LiftedAt = &v
		}
		rows[i] = r
	}
	snapshot.Rows = rows
	seed, err := json.Marshal(snapshot)
	if err != nil || len(seed) > maxTimedBytes {
		return "", ErrInvalid
	}
	return string(seed), nil
}

// InitTimedPaired creates a fresh synthetic queue. The clock is a trusted
// non-reentrant fixture dependency, sampled under the transaction lock.
// A zero clock reading signals unavailable time and never opens a gate.
func InitTimedPaired(ctx context.Context, root string, owner Owner, p PairIdentity, snapshot TimedSnapshot, clock func() time.Time) (*Queue, error) {
	return InitTimedPairedPinned(ctx, root, owner, p, snapshot, clock, protectedpath.ParentPin{})
}

// InitTimedPairedPinned fences the ledger to an already-held outer fixture.
func InitTimedPairedPinned(ctx context.Context, root string, owner Owner, p PairIdentity, snapshot TimedSnapshot, clock func() time.Time, parent protectedpath.ParentPin) (*Queue, error) {
	if !p.valid() || clock == nil {
		return nil, ErrInvalid
	}
	seed, err := timedSeed(snapshot, p.Domain)
	if err != nil {
		return nil, err
	}
	return openLedger(ctx, root, owner, Limits{MaxConcurrentBuilds: 1, QueueLimit: 1}, true, &p, true, &timedProfile{clock: clock, seed: seed, parent: parent})
}

// OpenTimedPaired validates the existing fixture without importing a
// schedule, replaying a review or advancing an activation.
func OpenTimedPaired(ctx context.Context, root string, owner Owner, domain string, clock func() time.Time) (*Queue, error) {
	return OpenTimedPairedPinned(ctx, root, owner, domain, clock, protectedpath.ParentPin{})
}

// OpenTimedPairedPinned checks the captured parent at the ledger boundary.
func OpenTimedPairedPinned(ctx context.Context, root string, owner Owner, domain string, clock func() time.Time, parent protectedpath.ParentPin) (*Queue, error) {
	return openTimedLedger(ctx, root, owner, domain, timedProfile{clock: clock, parent: parent})
}

func openTimedLedger(ctx context.Context, root string, owner Owner, domain string, profile timedProfile) (*Queue, error) {
	if profile.clock == nil || !validDomain(domain) {
		return nil, ErrInvalid
	}
	q, err := openLedger(ctx, root, owner, Limits{}, false, &PairIdentity{Domain: domain}, true, &profile)
	if err != nil {
		return nil, err
	}
	// The lease never revives a previous process's pending approval. With
	// evidence left over, permit reconciliation only; then close and open
	// the settled ledger explicitly before reviewing another request.
	q.recoveryOnly, err = transact(ctx, q, func(tx *sql.Tx) (bool, error) {
		var pending bool
		e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM switch_attempt)
			OR EXISTS(SELECT 1 FROM static_jobs WHERE status IN ('pending','running'))`).Scan(&pending)
		return pending, e
	})
	if err != nil {
		q.Close()
		return nil, err
	}
	return q, nil
}

func (q *Queue) tick(floor int64) (int64, error) {
	t := q.timedClock().UTC()
	if t.Year() < 1970 || t.Year() > 9999 || t.UnixMicro() <= 0 || t.UnixMicro() < floor {
		return 0, ErrLab
	}
	return t.UnixMicro(), nil
}

// Digest is consistency evidence for the owner-private test fixture, not
// authentication against a writer with control of the ledger.
func (q *Queue) timedDigest(p PairIdentity, raw string, checked int64) []byte {
	h := sha256.New()
	ns := "noust/timed-fixture/v5"
	if q.managed {
		ns = "noust/schedule-management/v6"
	}
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%s", ns, q.binding, p.Generation, p.Workspace, p.Domain, checked, raw)
	return h.Sum(nil)
}

func (q *Queue) seedTimed(ctx context.Context, tx *sql.Tx, raw string) error {
	now, err := q.tick(0)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO timed_fixture VALUES(1,?,?,?)", raw, now, q.timedDigest(*q.pair, raw, now))
	return err
}

type timedSource struct {
	snapshot TimedSnapshot
	calendar *freezeschedule.Calendar // only NJQ6: full metadata is the policy source
	raw      string
	checked  int64
}

func (q *Queue) readTimed(ctx context.Context, tx *sql.Tx) (timedSource, error) {
	var s timedSource
	var p PairIdentity
	var sum []byte
	err := tx.QueryRowContext(ctx, `SELECT t.snapshot,t.checked,t.digest,p.generation,p.workspace,p.domain
		FROM timed_fixture t JOIN paired_identity p ON p.id=t.id WHERE t.id=1`).Scan(&s.raw, &s.checked, &sum, &p.Generation, &p.Workspace, &p.Domain)
	if err != nil || !p.valid() || p.Domain != q.pair.Domain || q.pair.Generation != "" && p != *q.pair ||
		len(s.raw) > maxTimedBytes || s.checked <= 0 || time.UnixMicro(s.checked).UTC().Year() > 9999 ||
		!bytes.Equal(sum, q.timedDigest(p, s.raw, s.checked)) {
		return timedSource{}, ErrLab
	}
	if q.managed {
		if p.Workspace != managedNoPeer(p.Generation) {
			return timedSource{}, ErrLab
		}
		cal, err := decodeManaged(s.raw, p.Domain)
		if err != nil {
			return timedSource{}, ErrLab
		}
		s.calendar = &cal
		s.snapshot = TimedSnapshot{Domain: p.Domain, Target: PrimarySite, Trigger: AutomaticTrigger,
			Rollout: RolloutEnabled, Rows: cal.GateRows()}
		return s, nil
	}
	if json.Unmarshal([]byte(s.raw), &s.snapshot) != nil || !s.snapshot.valid(p.Domain) {
		return timedSource{}, ErrLab
	}
	// Missing/null required fields, unknown keys and duplicate keys are
	// not equivalent to their Go zero values, even in a re-digested row.
	encoded, err := json.Marshal(s.snapshot)
	if err != nil || string(encoded) != s.raw {
		return timedSource{}, ErrLab
	}
	return s, nil
}

// TimedReview belongs to a single live queue and the precise request,
// policy epoch and review time. It is not an external approval.
type TimedReview struct {
	q         *Queue
	request   Request
	epoch, at int64
}

// ReviewTimed binds the start of the no-hold interval. Even an entire
// window that passes before admission invalidates this receipt.
func (q *Queue) ReviewTimed(ctx context.Context, r Request, epoch int64) (TimedReview, error) {
	if q == nil || !q.timed() || r.Type == Rollback {
		return TimedReview{}, ErrTransition
	}
	if !r.valid() || r.Domain != q.pair.Domain {
		return TimedReview{}, ErrInvalid
	}
	return guardTransaction(ctx, q, func(tx *sql.Tx) (TimedReview, error) {
		if err := q.checkEpoch(ctx, tx, "", epoch); err != nil {
			return TimedReview{}, err
		}
		if err := q.requireNoSlot(ctx, tx); err != nil {
			return TimedReview{}, err
		}
		now, err := q.checkTimed(ctx, tx, 0, nil)
		if err != nil {
			return TimedReview{}, err
		}
		return TimedReview{q: q, request: r, epoch: epoch, at: now}, nil
	})
}

// EnqueueTimed rechecks the snapshot atomically with admission. The
// epoch alone cannot admit a job on NJQ5.
func (q *Queue) EnqueueTimed(ctx context.Context, r TimedReview) (Job, error) {
	if q == nil || !q.timed() || r.q != q || r.at <= 0 || r.request.Type == Rollback {
		return Job{}, ErrTransition
	}
	return q.enqueue(ctx, r.request, r.epoch, r.at)
}

// Only an explicit, successfully recorded denial may commit along the
// refusal path. A database failure, cancellation or failed commit always
// wins over the more specific policy error and returns no receipt.
type timedRefusal struct{ error }

func guardTransaction[T any](ctx context.Context, q *Queue, fn func(*sql.Tx) (T, error)) (T, error) {
	if q == nil || !q.timed() {
		return transact(ctx, q, fn)
	}
	if ctx == nil {
		var zero T
		return zero, ErrInvalid
	}
	if q.recoveryOnly {
		var zero T
		return zero, ErrTransition
	}
	var denied error
	v, err := transact(ctx, q, func(tx *sql.Tx) (T, error) {
		result, e := fn(tx)
		if r, ok := e.(timedRefusal); ok {
			denied = r.error
			var zero T
			return zero, nil
		}
		return result, e
	})
	if err != nil {
		return v, err
	}
	return v, denied
}

// checkTimed must run in guardTransaction and precede the corresponding
// mutation. The job, when supplied, was read under this same transaction.
func (q *Queue) checkTimed(ctx context.Context, tx *sql.Tx, since int64, j *Job) (int64, error) {
	s, err := q.readTimed(ctx, tx)
	if err != nil {
		return 0, err
	}
	now, err := q.tick(s.checked)
	if err != nil || since > s.checked {
		return 0, ErrLab
	}
	current := time.UnixMicro(now).UTC()
	v := s.snapshot
	gate, err := v.decision(current)
	if err != nil {
		return 0, ErrLab
	}
	var blocked error
	switch gate.Kind {
	case deployguard.Frozen:
		blocked = ErrPolicyFrozen
	case deployguard.Paused:
		blocked = ErrPolicyPaused
	case deployguard.Open:
		if since > 0 && v.crossed(time.UnixMicro(since).UTC(), current) {
			blocked = ErrPolicyStale
		}
	default:
		return 0, ErrLab
	}
	if now != s.checked {
		if err := q.saveTimed(ctx, tx, s.raw, s.checked, now); err != nil {
			return 0, err
		}
	}
	if blocked == nil {
		return now, nil
	}
	if j != nil {
		switch {
		case j.Status == Pending:
			_, err = q.change(ctx, tx, j.ID, Pending, `status='cancelled',finished=max(?,created)`, now)
		case j.Status == Running && !j.Activating:
			_, err = q.change(ctx, tx, j.ID, Running, "cancelling=1")
		default:
			return 0, ErrTransition
		}
		if err != nil {
			return 0, err
		}
	}
	return 0, timedRefusal{blocked}
}

// Since was an admitted, open instant. A later applicable start before or
// at now invalidates the intent even when no worker ran during the window.
// This revision's schedule is stable. NJQ6 policy edits retire the
// previous epoch. Lifted entries and zero-width intervals never apply.
func (s TimedSnapshot) crossed(since, now time.Time) bool {
	if s.Target == PreviewSite {
		return false
	}
	for _, r := range s.Rows {
		if r.LiftedAt != nil || r.Domain != nil && *r.Domain != s.Domain || r.EndsAt != nil && !r.EndsAt.After(r.StartsAt) {
			continue
		}
		if r.StartsAt.After(since) && !r.StartsAt.After(now) {
			return true
		}
	}
	return false
}

func (q *Queue) saveTimed(ctx context.Context, tx *sql.Tx, raw string, previous, now int64) error {
	r, e := tx.ExecContext(ctx, "UPDATE timed_fixture SET snapshot=?,checked=?,digest=? WHERE id=1 AND checked=?", raw, now, q.timedDigest(*q.pair, raw, now), previous)
	if e != nil {
		return e
	}
	if n, e := r.RowsAffected(); e != nil || n != 1 {
		return ErrStore
	}
	return nil
}
