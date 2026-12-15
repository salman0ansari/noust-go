// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

// This is deliberately not the Python jobs table or a new Noust schema.
// No foreign database can be adopted or migrated. Only the static queue
// uses application_id NJQ1 (0x4e4a5131) and this exact catalogue.
const (
	identityDDL = `CREATE TABLE lab_identity (
       id INTEGER PRIMARY KEY CHECK(id=1),
       binding TEXT NOT NULL CHECK(length(binding) BETWEEN 1 AND 256)
    ) STRICT`
	jobsDDL = `CREATE TABLE static_jobs (
       seq INTEGER PRIMARY KEY CHECK(seq BETWEEN 1 AND 4096),
       id TEXT UNIQUE NOT NULL CHECK(length(id)=8),
       kind TEXT NOT NULL CHECK(kind IN ('deploy','update','rollback')),
       domain TEXT NOT NULL CHECK(length(domain) BETWEEN 6 AND 253),
       release_id TEXT NOT NULL CHECK(length(release_id) BETWEEN 21 AND 255),
       status TEXT NOT NULL CHECK(status IN ('pending','running','completed','failed','cancelled')),
       created INTEGER NOT NULL CHECK(created>0),
       started INTEGER CHECK(started>=created),
       finished INTEGER CHECK(finished>=coalesce(started,created)),
       cancelling INTEGER NOT NULL DEFAULT 0 CHECK(cancelling IN (0,1)),
       activating INTEGER NOT NULL DEFAULT 0 CHECK(activating IN (0,1)),
       interrupted INTEGER NOT NULL DEFAULT 0 CHECK(interrupted IN (0,1)),
       CHECK ((status IN ('pending','running')) = (finished IS NULL)),
       CHECK (status!='pending' OR started IS NULL),
       CHECK (status NOT IN ('running','completed') OR started IS NOT NULL),
       CHECK (status!='failed' OR started IS NOT NULL OR interrupted=1),
       CHECK (interrupted=0 OR status='failed'),
       CHECK (activating=0 OR status='running'),
       CHECK (cancelling=0 OR (kind!='rollback' AND status='running' AND activating=0))
    ) STRICT`
	activeDDL = `CREATE UNIQUE INDEX running_domain ON static_jobs(domain) WHERE status='running'`
)

// Queue is one locked owner scope. Share the pointer across goroutines;
// never copy it. Close it when the lab session ends.
type Queue struct {
	dir          *os.File
	pool         *sql.DB
	db           *sql.Conn
	gate         chan struct{}
	binding      string
	owner        Owner
	limits       Limits
	now          func() time.Time
	pair         *PairIdentity
	freeze       bool             // protected policy ledger; manual hold is NJQ4/NJQ5 only
	timedClock   func() time.Time // NJQ5/6 guard clock, never a settlement timestamp
	managed      bool             // NJQ6, queue-only fixture; no workspace or activation
	recoveryOnly bool             // latched for the lifetime of an interrupted timed handle
	root         string           // named path even when the directory was acquired via a held parent
	timedParent  protectedpath.ParentPin
}

func (q *Queue) connect(ctx context.Context, path string) error {
	// The file already exists. The driver is never allowed to create it.
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_busy_timeout=0&_txlock=immediate&_synchronous=FULL"}
	pool, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return ErrStore
	}
	q.pool = pool
	pool.SetMaxOpenConns(1)
	q.db, err = pool.Conn(ctx)
	if err != nil {
		return ErrStore
	}
	if _, err = q.db.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return ErrStore
	}
	var mode string
	if q.freeze {
		if _, err = q.db.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
			return ErrStore
		}
		var foreignKeys int
		if q.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys) != nil || foreignKeys != 1 {
			return ErrLab
		}
		var syncMode int
		if q.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode) != nil || syncMode != 2 {
			return ErrLab
		}
	}
	if q.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode) != nil || mode != "delete" {
		return ErrLab
	}
	return nil
}

// Close drains the transaction in progress. It does not complete jobs.
// Only the next exclusive Open can mark unfinished jobs as interrupted.
func (q *Queue) Close() error {
	if q == nil || q.gate == nil {
		return nil
	}
	q.gate <- struct{}{}
	defer func() { <-q.gate }()
	var err error
	if q.db != nil {
		err = q.db.Close()
		q.db = nil
	}
	if q.pool != nil {
		err = errors.Join(err, q.pool.Close())
		q.pool = nil
	}
	if q.dir != nil {
		err = errors.Join(err, q.dir.Close())
		q.dir = nil
	}
	if err != nil {
		return ErrStore
	}
	return nil
}

func safe(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch err {
	case ErrLab, ErrLocked, ErrClosed, ErrInvalid, ErrDuplicate, ErrFull, ErrIdle, ErrUnknown, ErrTransition,
		ErrPolicyFrozen, ErrPolicyBusy, ErrPolicyStale, ErrPolicyConflict, ErrPolicyExhausted:
		return err
	}
	return ErrStore
}

// Holding the handle until rollback or commit prevents cancellation from
// returning a still-writing connection to another caller. _txlock=immediate
// and zero busy timeout make BEGIN itself non-waiting. SQL uses ctx. Once
// commit starts, caller cancellation must not hide a successful transition.
func transact[T any](ctx context.Context, q *Queue, fn func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	if q == nil || q.gate == nil {
		return zero, ErrClosed
	}
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case q.gate <- struct{}{}:
	}
	defer func() { <-q.gate }()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if q.db == nil {
		return zero, ErrClosed
	}
	if !q.pinned() {
		return zero, ErrLab
	}
	tx, err := q.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return zero, safe(ctx, err)
	}
	defer tx.Rollback()
	result, err := fn(tx)
	if err != nil {
		return zero, safe(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if tx.Commit() != nil {
		return zero, ErrStore
	}
	return result, nil
}

func (q *Queue) initialize(ctx context.Context, timed *timedProfile) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrStore
	}
	defer tx.Rollback()
	for _, ddl := range q.schema() {
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			return ErrStore
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO lab_identity(id,binding) VALUES(1,?)", q.binding); err != nil {
		return ErrStore
	}
	if q.pair != nil {
		if _, err := tx.ExecContext(ctx, "INSERT INTO paired_identity VALUES(1,?,?,?)", q.pair.Generation, q.pair.Workspace, q.pair.Domain); err != nil {
			return err
		}
	}
	if q.freeze {
		if _, err := tx.ExecContext(ctx, "INSERT INTO protected_policy VALUES(1,1,0,'')"); err != nil {
			return err
		}
	}
	if timed != nil {
		if err := q.seedTimed(ctx, tx, timed.seed); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (q *Queue) verify(ctx context.Context, tx *sql.Tx) error {
	var ok bool
	ddl := q.schema()[2:]
	args := []any{q.applicationID(), q.formatVersion(), len(ddl)}
	marks := make([]string, len(ddl))
	for i, sql := range ddl {
		args = append(args, sql)
		marks[i] = "?"
	}
	exact := "SELECT (SELECT application_id FROM pragma_application_id)=? " +
		"AND (SELECT user_version FROM pragma_user_version)=? " +
		"AND (SELECT count(*) FROM main.sqlite_schema WHERE sql IS NOT NULL)=? " +
		"AND (SELECT count(*) FROM main.sqlite_schema WHERE sql IN (" + strings.Join(marks, ",") + "))=?"
	// Last placeholder compares the matched SQL count, after the IN list.
	args = append(args, len(ddl))
	if tx.QueryRowContext(ctx, exact, args...).Scan(&ok) != nil || !ok {
		return ErrLab
	}
	var check, binding string
	if tx.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&check) != nil || check != "ok" ||
		tx.QueryRowContext(ctx, "SELECT binding FROM lab_identity WHERE id=1").Scan(&binding) != nil || binding != q.binding {
		return ErrLab
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+fields+" FROM static_jobs ORDER BY seq LIMIT ?", MaxRecords+1)
	if err != nil {
		return ErrLab
	}
	defer rows.Close()
	count, queued, running := 0, 0, 0
	exclusive := false
	for rows.Next() {
		job, err := q.scan(rows)
		if err != nil {
			return ErrLab
		}
		count++
		if job.Status == Pending && job.Type != Rollback {
			queued++
		}
		if job.Status == Running {
			running++
			exclusive = exclusive || job.Type == Rollback
		}
	}
	if rows.Err() != nil || count > MaxRecords || queued > q.limits.QueueLimit ||
		running > q.limits.MaxConcurrentBuilds || (exclusive && running > 1) {
		return ErrLab
	}
	if q.timed() {
		if _, err := q.readTimed(ctx, tx); err != nil {
			return err
		}
	}
	if q.freeze {
		return q.verifyFreeze(ctx, tx)
	}
	return nil
}

// All jobs are inert. There is no externally running unit to reattach.
func (q *Queue) recover(ctx context.Context) error {
	_, err := transact(ctx, q, func(tx *sql.Tx) (struct{}, error) {
		if err := q.verify(ctx, tx); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE static_jobs SET status='failed', interrupted=1,
           cancelling=0, activating=0, finished=max(?,coalesce(started,created))
           WHERE status IN ('pending','running')`, q.now().UnixMicro())
		return struct{}{}, err
	})
	return err
}
