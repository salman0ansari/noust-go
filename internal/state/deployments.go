// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
)

// The projection intentionally excludes free-form errors, logs, actors,
// hooks, commit messages, warnings, snapshot paths and CA output. They may
// contain credentials, and are not needed to navigate the history.
const deploymentColumns = `
       d.id, coalesce(d.domain,''), coalesce(d.status,''), coalesce(d.triggered_by,''),
       d.git_commit, d.git_branch, d.started_at, d.finished_at, d.duration_s,
       d.log_path IS NOT NULL, d.job_id, d.release_id, coalesce(d.schema_changed,0),
       d.cancelled_at, d.certificate_state, d.snapshot_backup IS NOT NULL,
       a.app_type, a.layout, coalesce(changes.ids,'[]')
`

// Materialize IDs first, then find schema changes once per distinct domain
// on the page, not once per candidate row. The latest 1,000 attempts per
// domain include changes outside the page (deployers/lifecycle.py).
const historyChanges = `,
domains AS (
    SELECT DISTINCT d.domain FROM page JOIN deployments AS d ON d.id=page.id
), changes AS MATERIALIZED (
    SELECT domains.domain, (SELECT json_group_array(id) FROM (
        SELECT recent.id FROM (
            SELECT id FROM deployments WHERE domain=domains.domain
            ORDER BY started_at DESC,id DESC LIMIT 1000
        ) AS recent JOIN deployments AS attempt ON attempt.id=recent.id
        WHERE attempt.schema_changed=1 ORDER BY recent.id
    )) AS ids FROM domains
)
`

const historyJoins = `
LEFT JOIN deployments AS d ON d.id=page.id
LEFT JOIN apps AS a ON a.domain=d.domain
LEFT JOIN changes ON changes.domain=d.domain
`

// Match web/api/deployments.py: first take up to 20,000 rows by start
// time for this domain, then apply status and trigger, and only then page
// by descending ID. The total precedes the cursor, even for an empty page.
const recentHistory = `
WITH recent AS (
    SELECT id,status,triggered_by FROM deployments`

const historyPage = `
    ORDER BY started_at DESC,id DESC LIMIT 20000
), matching AS MATERIALIZED (
    SELECT id FROM recent WHERE (?2='' OR status=?2) AND (?3='' OR triggered_by=?3)
), page AS MATERIALIZED (
    SELECT id FROM matching WHERE (?4 IS NULL OR id<?4) ORDER BY id DESC LIMIT ?5
)` + historyChanges + `
SELECT totals.n, ` + deploymentColumns + `
FROM (SELECT count(*) AS n FROM matching) AS totals
LEFT JOIN page ON 1` + historyJoins + `ORDER BY page.id DESC`

// Separate SQL avoids an OR that would disable the domain/start-time index.
const deploymentPageQuery = recentHistory + historyPage
const domainPageQuery = recentHistory + " WHERE domain=?1" + historyPage

// If all rows fit the 20,000-attempt window, the unfiltered page needs
// no time sort: the primary key already has the desired output order.
const allHistoryPage = `WITH page AS MATERIALIZED (
    SELECT id FROM deployments WHERE (?1 IS NULL OR id<?1) ORDER BY id DESC LIMIT ?2
)` + historyChanges + `SELECT ?3,` + deploymentColumns +
	`FROM (SELECT 1) AS totals LEFT JOIN page ON 1` + historyJoins + `ORDER BY page.id DESC`

const deploymentQuery = `WITH page AS (SELECT id FROM deployments WHERE id=?)` +
	historyChanges + `SELECT 1,` + deploymentColumns + ` FROM page` + historyJoins

func (f DeploymentFilter) validated() (DeploymentFilter, error) {
	if f.Domain != "" {
		domain, err := NormalizeDomain(f.Domain)
		if err != nil {
			return f, err
		}
		f.Domain = domain
	}
	if f.Limit == 0 {
		f.Limit = DefaultPageLimit
	}
	if f.Limit < 1 || f.Limit > MaxPageLimit {
		return f, ErrInvalidFilter
	}
	switch f.Status {
	case "", "queued", "running", "success", "failed", "rolled_back":
	default:
		return f, ErrInvalidFilter
	}
	switch f.Trigger {
	case "", "cli", "panel", "webhook":
	default:
		return f, ErrInvalidFilter
	}
	return f, nil
}

func (s *Store) ListDeployments(ctx context.Context, filter DeploymentFilter) (DeploymentList, error) {
	f, err := filter.validated()
	if err != nil {
		return DeploymentList{}, err
	}
	if f.Domain == "" && f.Status == "" && f.Trigger == "" {
		// Limit work on large snapshots. Both queries use the same pinned,
		// immutable database. As for every snapshot read, writers are forbidden.
		var n int
		err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM deployments LIMIT 20001)").Scan(&n)
		if err := readError(ctx, err); err != nil {
			return DeploymentList{}, err
		}
		if n <= 20000 {
			return s.deploymentRows(ctx, f.Limit, allHistoryPage, f.BeforeID, f.Limit+1, n)
		}
	}
	query := deploymentPageQuery
	if f.Domain != "" {
		query = domainPageQuery
	}
	return s.deploymentRows(ctx, f.Limit, query, f.Domain, f.Status, f.Trigger, f.BeforeID, f.Limit+1)
}

// ListRecentDeployments implements the distinct webhook history window:
// filter by trigger only after taking 200 attempts in start-time order.
// The caller checks app visibility first.
func (s *Store) ListRecentDeployments(ctx context.Context, domain string) ([]Deployment, error) {
	key, err := NormalizeDomain(domain)
	if err != nil {
		return nil, err
	}
	// Bound the input before projecting history, even when many attempts share a timestamp.
	const query = `WITH page AS MATERIALIZED (
		SELECT id FROM deployments WHERE domain=? ORDER BY started_at DESC,id DESC LIMIT 200
	)` + historyChanges + `SELECT (SELECT count(*) FROM page),` + deploymentColumns + ` FROM page` +
		historyJoins + `ORDER BY d.started_at DESC,d.id DESC`
	result, err := s.deploymentRows(ctx, 200, query, key)
	return result.Items, err
}

func (s *Store) deploymentRows(ctx context.Context, limit int, query string, args ...any) (DeploymentList, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return DeploymentList{}, readError(ctx, err)
	}
	defer rows.Close()
	result := DeploymentList{Items: []Deployment{}}
	var scan deploymentRow
	for rows.Next() {
		item, err := scan.read(rows, &result.Total)
		if err != nil {
			return DeploymentList{}, readError(ctx, err)
		}
		if item == nil {
			// For an empty page the outer join still returned the total.
			continue
		}
		if len(result.Items) == limit {
			id := result.Items[limit-1].ID
			result.NextBeforeID = &id
			break
		}
		if len(result.Items) == 0 {
			result.Items = make([]Deployment, 0, min(limit, result.Total))
		}
		result.Items = append(result.Items, *item)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return DeploymentList{}, err
	}
	return result, nil
}

func (s *Store) GetDeployment(ctx context.Context, id int64) (Deployment, error) {
	var total int
	var scan deploymentRow
	item, err := scan.read(s.db.QueryRowContext(ctx, deploymentQuery, id), &total)
	if err := readError(ctx, err); err != nil {
		return Deployment{}, err
	}
	if item == nil {
		return Deployment{}, ErrNotFound
	}
	return *item, nil
}

// Keep one set of scan destinations per query. A schema-change list is
// shared by all rows for a domain. Reuse only the most recent parsed list;
// each returned deployment owns a fresh slice and can be modified freely.
type deploymentRow struct {
	item              Deployment
	id                *int64
	appType, layout   *string
	hasSnapshot       bool
	changes, previous string
	ids               []int64
	dest              []any
}

func (r *deploymentRow) read(row scanner, total *int) (*Deployment, error) {
	item := &r.item
	if r.dest == nil {
		r.dest = []any{total, &r.id, &item.Domain, &item.Status, &item.TriggeredBy,
			&item.GitCommit, &item.GitBranch, &item.StartedAt, &item.FinishedAt, &item.DurationS,
			&item.HasLog, &item.JobID, &item.ReleaseID, &item.SchemaChanged,
			&item.CancelledAt, &item.CertificateState, &r.hasSnapshot,
			&r.appType, &r.layout, &r.changes}
	}
	if err := row.Scan(r.dest...); err != nil || r.id == nil {
		return nil, err
	}
	if item.DurationS != nil && (math.IsNaN(*item.DurationS) || math.IsInf(*item.DurationS, 0)) {
		return nil, ErrRead
	}
	item.ID = *r.id
	item.SchemaChangedBetween = []int64{}
	if r.changes != "[]" {
		if r.previous != r.changes || r.ids == nil {
			if err := json.Unmarshal([]byte(r.changes), &r.ids); err != nil {
				return nil, err
			}
			r.previous = r.changes
		}
		// IDs are distinct and in ascending order; exclude this ID itself.
		start, equal := slices.BinarySearch(r.ids, item.ID)
		if equal {
			start++
		}
		if start < len(r.ids) {
			item.SchemaChangedBetween = slices.Clone(r.ids[start:])
		}
	}
	item.StartedAt = isoOffset(item.StartedAt)
	item.FinishedAt = isoOffset(item.FinishedAt)
	item.CancelledAt = isoOffset(item.CancelledAt)
	item.Cancelled = item.CancelledAt != nil
	item.Hooks = []struct{}{}
	reason := rollbackReason(*item, r.appType, r.layout, r.hasSnapshot)
	item.RollbackUnavailableReason = &reason
	return item, nil
}

// Only report reasons inferable offline. No probing of a checkout, filesystem,
// container engine, backup service or a path supplied by the database.
func rollbackReason(item Deployment, appType, layout *string, hasSnapshot bool) string {
	switch {
	case appType == nil:
		return item.Domain + " is no longer deployed"
	case item.Status != "success" && item.Status != "rolled_back":
		return fmt.Sprintf("Deployment %d did not finish serving anything to go back to", item.ID)
	case (layout != nil && *layout == "releases" || *appType == "container") && item.ReleaseID == nil:
		return fmt.Sprintf("Deployment %d built no release", item.ID)
	case layout != nil && *layout == "inplace" && !hasSnapshot && *appType != "container" && *appType != "docker-compose" && *appType != "monorepo":
		if item.GitCommit != nil && *item.GitCommit != "" {
			return fmt.Sprintf("No backup holds what deployment %d produced; rebuild its commit instead", item.ID)
		}
		return fmt.Sprintf("No backup holds what deployment %d produced; restore a backup with noust rollback %s", item.ID, item.Domain)
	default:
		return "Rollback is unavailable in a read-only snapshot"
	}
}
