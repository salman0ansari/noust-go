// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"encoding/json"
	"strings"
)

// One query for both views. Do not select env_vars, service commands,
// environment, raw webhook secrets or private key locations. Select one
// service for a multi-unit app and break latest-deployment ties by ID.
const appsQuery = `
SELECT a.domain, a.app_type, a.is_static, a.app_path, a.source,
       a.status, a.deployed_at, a.ssl_enabled,
       a.branch, a.follow_tags, a.port, a.layout, a.keep_releases,
       a.memory_max_mb, a.cpu_quota_percent, a.tasks_max,
       a.health_path, a.health_expect, a.health_timeout,
       a.webhook_secret IS NOT NULL, a.zero_downtime, a.active_color,
       a.preview_parent, a.backup_before_update, s.name, s.user,
       t.slug, p.slug, e.slug,
       (SELECT json_group_array(tag) FROM (
           SELECT tag FROM app_tags WHERE app_id=a.id ORDER BY tag
       )),
       d.id, d.status, d.finished_at, d.git_commit, d.cancelled_at IS NOT NULL
FROM apps AS a
LEFT JOIN projects AS p ON p.id=a.project_id
LEFT JOIN teams AS t ON t.id=p.team_id
LEFT JOIN environments AS e ON e.id=a.environment_id
LEFT JOIN services AS s ON s.id=(
    SELECT id FROM services WHERE app_id=a.id ORDER BY id LIMIT 1
)
LEFT JOIN deployments AS d ON d.id=(
    -- Pick the latest time in index order, then walk that one time
    -- backwards by rowid. Avoid sorting every same-second attempt.
    SELECT id FROM deployments WHERE domain=a.domain AND started_at IS (
        SELECT started_at FROM deployments WHERE domain=a.domain
        ORDER BY started_at DESC LIMIT 1
    ) ORDER BY id DESC LIMIT 1
)
`

// ListApps reports the static inventory, not a cached assertion that any
// process is currently alive or enabled. Tags and owner slugs are normalized
// as in app_tags.py and teams/scoped.py.
func (s *Store) ListApps(ctx context.Context, f AppFilter) (AppList, error) {
	query := appsQuery + " WHERE 1=1"
	args := []any{}
	for _, pair := range []struct{ column, value string }{
		{"t.slug", f.Team}, {"p.slug", f.Project}, {"e.slug", f.Environment},
	} {
		if pair.value != "" {
			query += " AND " + pair.column + "=?"
			args = append(args, strings.ToLower(strings.TrimSpace(pair.value)))
		}
	}
	if f.Tag != "" {
		tag, err := NormalizeTag(f.Tag)
		if err != nil {
			return AppList{}, err
		}
		query += " AND EXISTS (SELECT 1 FROM app_tags WHERE app_id=a.id AND tag=?)"
		args = append(args, tag)
	}
	const order = " ORDER BY a.created_at DESC,a.id ASC"
	if len(args) == 0 {
		query = appsQuery + order
	} else {
		query += order
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return AppList{}, readError(ctx, err)
	}
	defer rows.Close()
	var capacity int
	if len(args) == 0 {
		capacity = int(s.appCapacity.Load())
	}
	apps := make([]AppInfo, 0, capacity)
	var scan appRow
	for rows.Next() {
		app, err := scan.read(rows)
		if err != nil {
			return AppList{}, readError(ctx, err)
		}
		apps = append(apps, app)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return AppList{}, err
	}
	// Avoid repeated growth/copying of large app structs, without counting
	// rows up front or preallocating for a filtered or unbounded result.
	if len(args) == 0 && capacity == 0 {
		s.appCapacity.Store(int32(min(len(apps), 2048)))
	}
	return AppList{Apps: apps, Total: len(apps)}, nil
}

func (s *Store) GetApp(ctx context.Context, domain string) (AppInfo, error) {
	key, err := NormalizeDomain(domain)
	if err != nil {
		return AppInfo{}, err
	}
	var scan appRow
	app, err := scan.read(s.db.QueryRowContext(ctx, appsQuery+" WHERE a.domain=?", key))
	if err := readError(ctx, err); err != nil {
		return AppInfo{}, err
	}
	return app, nil
}

type scanner interface {
	Scan(...any) error
}

// Allocate a single set of scan destinations per query. Values returned
// from read own their slices and optional fields, not the next row's data.
type appRow struct {
	app                   AppInfo
	source, color, status *string
	lastID                *int64
	last                  LastDeployment
	tags                  []byte
	dest                  []any
}

func (r *appRow) read(row scanner) (AppInfo, error) {
	if r.dest == nil {
		app := &r.app
		r.dest = []any{
			&app.Domain, &app.AppType, &app.IsStatic, &app.Path, &r.source,
			&app.StoredStatus, &app.DeployedAt, &app.SSLEnabled,
			&app.Branch, &app.FollowTags, &app.Port, &app.Layout, &app.KeepReleases,
			&app.MemoryMaxMB, &app.CPUQuotaPercent, &app.TasksMax,
			&app.HealthPath, &app.HealthExpect, &app.HealthTimeout,
			&app.WebhookEnabled, &app.ZeroDowntime, &r.color,
			&app.PreviewParent, &app.BackupBeforeUpdate, &app.Unit, &app.RunAs,
			&app.Team, &app.Project, &app.Environment, &r.tags,
			&r.lastID, &r.status, &r.last.FinishedAt, &r.last.GitCommit, &r.last.Cancelled,
		}
	}
	if err := row.Scan(r.dest...); err != nil {
		return AppInfo{}, err
	}
	app := r.app
	if err := json.Unmarshal(r.tags, &app.Tags); err != nil {
		return AppInfo{}, err
	}
	app.Name = app.Domain
	app.BuildCommand = []string{}
	app.Source = publicSource(r.source)
	if app.HealthPath != nil {
		// Do not return query parameters from a saved health probe.
		path, _, _ := strings.Cut(*app.HealthPath, "?")
		if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
			app.HealthPath = &path
		} else {
			app.HealthPath = nil
		}
	}
	app.Status = "unknown"
	if app.IsStatic && app.AppType != "php-fpm" {
		app.Status = "static"
	}
	if app.Port != nil && *app.Port != 0 {
		port := *app.Port
		if app.ZeroDowntime && app.AppType != "docker-compose" && r.color != nil && *r.color == "green" {
			port++
		}
		app.ServingPort = &port
	}
	if r.lastID != nil && r.status != nil {
		last := r.last
		last.ID = *r.lastID
		last.Status = *r.status
		last.FinishedAt = isoOffset(last.FinishedAt)
		app.LastDeployment = &last
	}
	return app, nil
}
