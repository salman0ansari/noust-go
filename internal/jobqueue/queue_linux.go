// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"database/sql"
	"time"
)

const fields = `id,kind,domain,release_id,status,created,started,finished,cancelling,activating,interrupted`

func (q *Queue) scan(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var created int64
	var start, end sql.NullInt64
	err := row.Scan(&j.ID, &j.Type, &j.Domain, &j.ReleaseID, &j.Status, &created, &start, &end,
		&j.CancelRequested, &j.Activating, &j.Interrupted)
	if err == sql.ErrNoRows {
		return Job{}, ErrUnknown
	}
	if err != nil {
		return Job{}, err
	}
	j.Owner = q.owner
	j.CreatedAt = time.UnixMicro(created).UTC()
	if start.Valid {
		v := time.UnixMicro(start.Int64).UTC()
		j.StartedAt = &v
	}
	if end.Valid {
		v := time.UnixMicro(end.Int64).UTC()
		j.FinishedAt = &v
	}
	if !j.Request.valid() || j.Status.State() == "" || j.CreatedAt.Year() > 9999 ||
		j.StartedAt != nil && j.StartedAt.Year() > 9999 || j.FinishedAt != nil && j.FinishedAt.Year() > 9999 {
		return Job{}, ErrStore
	}
	return j, nil
}

func (q *Queue) get(ctx context.Context, tx *sql.Tx, id string) (Job, error) {
	return q.scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM static_jobs WHERE id=?", id))
}

func (q *Queue) Get(ctx context.Context, id string) (Job, error) {
	if !idPattern.MatchString(id) {
		return Job{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (Job, error) { return q.get(ctx, tx, id) })
}

// List mirrors historical ordering, not dispatch order. Filters are exact
// and applied before the limit. An empty result is an empty list.
func (q *Queue) List(ctx context.Context, f Filter) ([]Job, error) {
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > 100 || (f.Domain != "" && !validDomain(f.Domain)) || (f.Status != "" && f.Status.State() == "") {
		return nil, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) ([]Job, error) {
		rows, err := tx.QueryContext(ctx, `SELECT `+fields+` FROM static_jobs
            WHERE (?='' OR domain=?) AND (?='' OR status=?)
            ORDER BY created DESC,id DESC LIMIT ?`, f.Domain, f.Domain, f.Status, f.Status, f.Limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]Job, 0)
		for rows.Next() {
			j, err := q.scan(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, j)
		}
		return out, rows.Err()
	})
}

// Enqueue reserves one immutable identity. Reusing a job ID never updates
// an existing request, including a completed one.
func (q *Queue) Enqueue(ctx context.Context, r Request) (Job, error) {
	if q.freeze {
		return Job{}, ErrTransition
	}
	return q.enqueue(ctx, r, 0, 0)
}
func (q *Queue) enqueue(ctx context.Context, r Request, epoch, reviewedAt int64) (Job, error) {
	if !r.valid() || q.pair != nil && r.Domain != q.pair.Domain {
		return Job{}, ErrInvalid
	}
	return guardTransaction(ctx, q, func(tx *sql.Tx) (Job, error) {
		if q.freeze {
			if err := q.checkEpoch(ctx, tx, "", epoch); err != nil {
				return Job{}, err
			}
			if err := q.requireNoSlot(ctx, tx); err != nil {
				return Job{}, err
			}
		}
		var duplicate bool
		var waiting, last int
		if err := tx.QueryRowContext(ctx, `SELECT
            EXISTS(SELECT 1 FROM static_jobs WHERE id=?),
            COUNT(*) FILTER (WHERE status='pending' AND kind!='rollback'),
            COALESCE(MAX(seq),0) FROM static_jobs`, r.ID).Scan(&duplicate, &waiting, &last); err != nil {
			return Job{}, err
		}
		if q.pair != nil && r.Type != Rollback && !duplicate {
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM static_jobs WHERE kind!='rollback' AND release_id=?)", r.ReleaseID).Scan(&duplicate); err != nil {
				return Job{}, err
			}
		}
		if duplicate {
			return Job{}, ErrDuplicate
		}
		if last >= MaxRecords || r.Type != Rollback && waiting >= q.limits.QueueLimit {
			return Job{}, ErrFull
		}
		var created int64
		if q.timed() {
			if reviewedAt <= 0 {
				return Job{}, ErrTransition
			}
			tick, err := q.checkTimed(ctx, tx, reviewedAt, nil)
			if err != nil {
				return Job{}, err
			}
			created = tick
		} else {
			created = q.now().UnixMicro()
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO static_jobs(id,kind,domain,release_id,status,created)
            VALUES(?,?,?,?,'pending',?)`, r.ID, r.Type, r.Domain, r.ReleaseID, created)
		if err != nil {
			return Job{}, err
		}
		if q.freeze {
			// The SQLite connection and rowid both belong to this transaction.
			if _, err := tx.ExecContext(ctx, `INSERT INTO job_revisions(seq,revision) VALUES(last_insert_rowid(),?)`, epoch); err != nil {
				return Job{}, err
			}
		}
		return q.get(ctx, tx, r.ID)
	})
}

// Claim is a local receipt for a running job. Its display copy Job is
// informational only; changing or reconstructing it conveys no authority.
type Claim struct {
	Job   Job
	queue *Queue
	id    string
}

// Claim atomically reserves the first eligible unit. Busy applications
// may be skipped, but an exclusive rollback blocks everything behind it.
// ErrIdle also covers waiting on a slot, domain or rollback barrier.
func (q *Queue) Claim(ctx context.Context) (Claim, error) {
	if q != nil && q.freeze {
		return Claim{}, ErrTransition
	}
	return q.claim(ctx, 0)
}
func (q *Queue) claim(ctx context.Context, epoch int64) (Claim, error) {
	return guardTransaction(ctx, q, func(tx *sql.Tx) (Claim, error) {
		if q.freeze {
			if err := q.checkEpoch(ctx, tx, "", epoch); err != nil {
				return Claim{}, err
			}
			if err := q.requireNoSlot(ctx, tx); err != nil {
				return Claim{}, err
			}
		}
		var running, exclusive int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(*) FILTER (WHERE kind='rollback')
            FROM static_jobs WHERE status='running'`).Scan(&running, &exclusive); err != nil {
			return Claim{}, err
		}
		if exclusive != 0 || running >= q.limits.MaxConcurrentBuilds {
			return Claim{}, ErrIdle
		}
		var id string
		var kind Kind
		err := tx.QueryRowContext(ctx, `SELECT p.id,p.kind FROM static_jobs p
            WHERE p.status='pending' AND (p.kind='rollback' OR NOT EXISTS (
                SELECT 1 FROM static_jobs other WHERE other.status='running' AND other.domain=p.domain))
            ORDER BY p.seq LIMIT 1`).Scan(&id, &kind)
		if err == sql.ErrNoRows || kind == Rollback && running != 0 {
			return Claim{}, ErrIdle
		}
		if err != nil {
			return Claim{}, err
		}
		if q.freeze {
			if kind == Rollback {
				return Claim{}, ErrTransition
			}
			if err := q.checkEpoch(ctx, tx, id, epoch); err != nil {
				return Claim{}, err
			}
		}
		var started int64
		if q.timed() {
			waiting, err := q.get(ctx, tx, id)
			if err != nil {
				return Claim{}, err
			}
			tick, err := q.checkTimed(ctx, tx, waiting.CreatedAt.UnixMicro(), &waiting)
			if err != nil {
				return Claim{}, err
			}
			started = tick
		} else {
			started = q.now().UnixMicro()
		}
		j, err := q.change(ctx, tx, id, Pending, `status='running', started=max(?,created)`, started)
		if err != nil {
			return Claim{}, err
		}
		return Claim{Job: j, queue: q, id: id}, nil
	})
}

// set is always a fixed SQL fragment from this file, never caller input.
func (q *Queue) change(ctx context.Context, tx *sql.Tx, id string, expected Status, set string, args ...any) (Job, error) {
	args = append(args, id, expected)
	res, err := tx.ExecContext(ctx, "UPDATE static_jobs SET "+set+" WHERE id=? AND status=?", args...)
	if err != nil {
		return Job{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Job{}, ErrTransition
	}
	return q.get(ctx, tx, id)
}

// Cancel removes a waiting job immediately. A running build needs an
// acknowledgement from its claimant. A running rollback cannot be stopped.
func (q *Queue) Cancel(ctx context.Context, id string) (Job, error) {
	if q != nil && q.recoveryOnly {
		return Job{}, ErrTransition
	}
	if !idPattern.MatchString(id) {
		return Job{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (Job, error) {
		j, err := q.get(ctx, tx, id)
		if err != nil {
			return Job{}, err
		}
		switch {
		case j.Status == Pending:
			return q.change(ctx, tx, id, Pending, `status='cancelled',finished=max(?,created)`, q.now().UnixMicro())
		case j.Status == Running && j.Type != Rollback && !j.Activating:
			return q.change(ctx, tx, id, Running, "cancelling=1")
		default:
			return Job{}, ErrTransition
		}
	})
}

// BeginActivation closes the cancellation window; it does not activate a
// release. The claimant must separately supply the observed terminal outcome.
func (q *Queue) BeginActivation(ctx context.Context, c Claim) (Job, error) {
	if q.pair != nil {
		return Job{}, ErrTransition
	}
	if c.queue != q || c.id == "" {
		return Job{}, ErrTransition
	}
	return transact(ctx, q, func(tx *sql.Tx) (Job, error) {
		j, err := q.get(ctx, tx, c.id)
		if err != nil {
			return Job{}, err
		}
		if j.Status != Running || j.Activating || j.CancelRequested {
			return Job{}, ErrTransition
		}
		return q.change(ctx, tx, c.id, Running, "activating=1")
	})
}

// Finish accepts exactly one terminal outcome per claimed job. Completion
// requires BeginActivation. Cancellation requires a pending cancel request.
func (q *Queue) Finish(ctx context.Context, c Claim, outcome Status) (Job, error) {
	if c.queue != q || c.id == "" {
		return Job{}, ErrTransition
	}
	if outcome != Completed && outcome != Failed && outcome != Cancelled {
		return Job{}, ErrInvalid
	}
	return transact(ctx, q, func(tx *sql.Tx) (Job, error) {
		j, err := q.get(ctx, tx, c.id)
		if err != nil {
			return Job{}, err
		}
		// Do not race a last-minute freeze with the coordinator's earlier
		// observation. Only paired settlement can record a protected success.
		if q.freeze && j.CancelRequested && !j.Activating {
			outcome = Cancelled
		}
		if j.Status != Running || q.pair != nil && j.Activating || (outcome == Completed && !j.Activating) || (outcome == Cancelled && !j.CancelRequested) {
			return Job{}, ErrTransition
		}
		return q.change(ctx, tx, c.id, Running, `status=?, finished=max(?,started), cancelling=0, activating=0`, outcome, q.now().UnixMicro())
	})
}
