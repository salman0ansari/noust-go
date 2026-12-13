// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"regexp"
	"time"
)

const (
	DefaultJobLimit = 50
	MaxJobLimit     = 100

	// Unlike the history route, /active has no paging contract. Bound the
	// result even on a damaged snapshot and never return a partial success.
	maxActiveJobs = 2048
)

type JobFilter struct {
	Status, Domain string
	Limit          int
}

// JobRecord is a projection of the jobs table, not a live queue entry.
// Free-form name, description, actor, error, result and log path must
// never be passed on. Only the integer deployment link is retained.
type JobRecord struct {
	ID, Type, Status, Domain string
	Progress, TotalSteps     int
	CreatedAt                string
	StartedAt, CompletedAt   *string
	DeploymentID             *int64
}

var jobID = regexp.MustCompile("^[0-9a-f]{1,36}$")

// JobState implements core/delivery_queue.py:VISIBLE_STATES. A missing
// mapping means a malformed stored status or an unknown query filter.
func JobState(status string) string {
	switch status {
	case "pending":
		return "queued"
	case "completed":
		return "succeeded"
	case "running", "failed", "cancelled":
		return status
	default:
		return ""
	}
}

// Extract only an actual JSON integer. The outer CASE prevents malformed
// JSON from aborting the page. json_type alone also calls integers outside
// int64 "integer", which SQLite can only return as lossy floating point.
const jobSelect = `
SELECT j.id,j.type,j.status,coalesce(j.domain,''),j.progress,j.total_steps,
       j.created_at,j.started_at,j.finished_at,
       CASE WHEN json_valid(j.result_json) THEN
           CASE WHEN json_type(j.result_json,'$.deployment_id')='integer'
                 AND typeof(json_extract(j.result_json,'$.deployment_id'))='integer'
                THEN json_extract(j.result_json,'$.deployment_id') END
       END
FROM main.jobs AS j`

const activeWhere = " WHERE status IN ('pending','running')"

// The inventory can be opened without a jobs table. Do not mistake a
// missing table for empty history, or read rows from a view or virtual
// table with this name. A Store pins a single immutable database.
func (s *Store) checkJobs(ctx context.Context) error {
	const query = `SELECT EXISTS (
		SELECT 1 FROM pragma_table_list WHERE schema='main' AND name='jobs' AND type='table'
	)`
	var present bool
	if err := s.db.QueryRowContext(ctx, query).Scan(&present); err != nil {
		return readError(ctx, err)
	}
	if !present {
		return ErrSchema
	}
	return nil
}

// ListJobs returns a page plus the count captured as pending or running
// across the whole snapshot, independent of the page and its filters.
// The snapshot operator sees deleted applications and server-wide jobs too.
func (s *Store) ListJobs(ctx context.Context, f JobFilter) ([]JobRecord, int, error) {
	if f.Limit == 0 {
		f.Limit = DefaultJobLimit
	}
	if f.Limit < 1 || f.Limit > MaxJobLimit || (f.Status != "" && JobState(f.Status) == "") {
		return nil, 0, ErrInvalidFilter
	}
	if err := s.checkJobs(ctx); err != nil {
		return nil, 0, err
	}
	var active int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM main.jobs"+activeWhere).Scan(&active); err != nil {
		return nil, 0, readError(ctx, err)
	}
	// Only fixed clauses are appended. Unlike deployment history, this
	// endpoint compares a nonempty domain literally and case-sensitively.
	query := jobSelect + " WHERE 1=1"
	var args []any
	if f.Status != "" {
		query += " AND j.status=?"
		args = append(args, f.Status)
	}
	if f.Domain != "" {
		query += " AND j.domain=?"
		args = append(args, f.Domain)
	}
	query += " ORDER BY j.created_at DESC,j.id DESC LIMIT ?"
	items, err := s.jobRows(ctx, query, append(args, f.Limit)...)
	if err != nil {
		return nil, 0, err
	}
	return items, active, nil
}

// ListActiveJobs reads recorded states only. The live manager iterates in
// insertion order; rowid is the closest durable equivalent in JOBS_SCHEMA_SQL.
func (s *Store) ListActiveJobs(ctx context.Context) ([]JobRecord, error) {
	if err := s.checkJobs(ctx); err != nil {
		return nil, err
	}
	items, err := s.jobRows(ctx, jobSelect+activeWhere+" ORDER BY j.rowid LIMIT ?", maxActiveJobs+1)
	if len(items) > maxActiveJobs {
		return nil, ErrRead
	}
	return items, err
}

func (s *Store) GetJob(ctx context.Context, id string) (JobRecord, error) {
	if !jobID.MatchString(id) {
		return JobRecord{}, ErrInvalidFilter
	}
	if err := s.checkJobs(ctx); err != nil {
		return JobRecord{}, err
	}
	item, err := scanJob(s.db.QueryRowContext(ctx, jobSelect+" WHERE j.id=?", id))
	if err != nil {
		return JobRecord{}, readError(ctx, err)
	}
	return item, nil
}

func (s *Store) jobRows(ctx context.Context, query string, args ...any) ([]JobRecord, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	items := []JobRecord{}
	for rows.Next() {
		item, err := scanJob(rows)
		if err != nil {
			return nil, readError(ctx, err)
		}
		items = append(items, item)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return nil, err
	}
	return items, nil
}

func scanJob(row scanner) (JobRecord, error) {
	var j JobRecord
	if err := row.Scan(&j.ID, &j.Type, &j.Status, &j.Domain, &j.Progress, &j.TotalSteps,
		&j.CreatedAt, &j.StartedAt, &j.CompletedAt, &j.DeploymentID); err != nil {
		return JobRecord{}, err
	}
	if !jobID.MatchString(j.ID) || JobState(j.Status) == "" {
		return JobRecord{}, ErrRead
	}
	if j.Domain != "" {
		normalized, err := NormalizeDomain(j.Domain)
		if err != nil || normalized != j.Domain {
			return JobRecord{}, ErrRead
		}
	}
	// isoOffset intentionally passes unrecognized input through. Jobs must
	// never echo arbitrary text in place of a timestamp.
	for _, stamp := range []*string{&j.CreatedAt, j.StartedAt, j.CompletedAt} {
		if stamp != nil && *stamp != "" {
			*stamp = *isoOffset(stamp)
			if _, err := time.Parse(time.RFC3339Nano, *stamp); err != nil {
				return JobRecord{}, ErrRead
			}
		}
	}
	return j, nil
}
