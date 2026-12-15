// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

const staticDemoMark = "static-demo-v2\n"

//go:embed static_demo.sql
var staticDemoSQL string

// Noust 4.3.0 writes equal naive app timestamps and a UTC-seconds primary
// timestamp. Use a fixed fictional fixture clock, not the operator's local
// clock or the time of an imaginary deployment. At most 15 insertions.
func fixtureTimes(id int64) (string, string) {
	t := time.Date(2026, 1, 2, 3, 4, int(id), 123456000, time.UTC)
	return t.Format("2006-01-02T15:04:05.000000"), t.Format("2006-01-02T15:04:05+00:00")
}

func storedDomains(ctx context.Context, tx *sql.Tx, query string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, errMetadata
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil || len(names) >= maxBackups-1 {
			return nil, errMetadata
		}
		names = append(names, name)
	}
	if rows.Err() != nil {
		return nil, errMetadata
	}
	return names, nil
}

// Name reservation, the explicit parent lookup, and both inserts are on
// the same owned, unpublished SQLite transaction. There is no discovery,
// background work or creation of a service, user, path or DNS record.
func insertStatic(ctx context.Context, tx *sql.Tx, c appshape.Creation) (any, error) {
	var o appshape.Owner
	const query = `SELECT t.slug,p.slug,e.slug,t.id,p.id,e.id,p.team_id,e.project_id
        FROM teams t JOIN projects p ON t.id=p.team_id JOIN environments e ON e.project_id=p.id
        WHERE t.slug=? AND p.slug=? AND e.slug=?`
	err := uniqueTarget(ctx, tx, query, []any{c.Team, c.Project, c.Environment}, &o.Team, &o.Project, &o.Environment, &o.TeamID,
		&o.ProjectID, &o.EnvironmentID, &o.ProjectTeamID, &o.EnvironmentProjectID)
	if err != nil {
		return nil, err
	}
	record, err := c.Bind(o)
	if err != nil {
		return nil, errDemo
	}
	apps, err := storedDomains(ctx, tx, "SELECT domain FROM apps")
	if err != nil {
		return nil, err
	}
	names, err := storedDomains(ctx, tx, "SELECT domain FROM domains")
	if err != nil {
		return nil, err
	}
	if err = c.CheckAvailable(apps, names); err != nil {
		if errors.Is(err, appshape.ErrConflict) {
			return nil, errDomain
		}
		return nil, errDemo
	}
	if len(apps) != len(names) {
		return nil, errDemo
	}
	id := int64(len(apps) + 1)
	created, primaryAt := fixtureTimes(id)
	const insert = `INSERT INTO apps (
        domain,project_id,environment_id,app_type,app_path,source,status,layout,keep_releases,
        is_static,ssl_enabled,backup_before_update,zero_downtime,created_at,updated_at)
        VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	check := func(stmt string, args ...any) bool {
		result, e := tx.ExecContext(ctx, stmt, args...)
		if e != nil {
			return false
		}
		last, e := result.LastInsertId()
		if e != nil || last != id {
			return false
		}
		count, e := result.RowsAffected()
		return e == nil && count == 1
	}
	if !check(insert, record.Domain, record.ProjectID, record.EnvironmentID, record.AppType, record.AppPath,
		record.Source, record.Status, record.Layout, record.KeepReleases, record.IsStatic, record.SSLEnabled,
		record.BackupBeforeUpdate, record.ZeroDowntime, created, created) {
		return nil, errMetadata
	}
	const primary = "INSERT INTO domains (app_id,domain,kind,created_at,enabled,certificate) VALUES(?,?,?,?,?,?)"
	p := record.Primary
	if !check(primary, id, p.Domain, p.Kind, primaryAt, p.Enabled, p.Certificate) {
		return nil, errMetadata
	}
	return map[string]any{
		"app_id": id, "primary_id": id, "domain": record.Domain, "team": o.Team, "project": o.Project,
		"environment": o.Environment, "type": "static", "deployed": false, "healthy": nil,
	}, nil
}

// The complete profile is pinned by its generated schema. Quick-check
// validates the CHECK constraints even on inactive backups. Cross-table
// constraints, exact typed defaults and every timestamp are checked here.
const staticInventory = `SELECT a.id,a.domain,a.created_at,d.created_at,
    t.slug,p.slug,e.slug,t.id,p.id,e.id,p.team_id,e.project_id,
    a.project_id,a.environment_id,a.app_type,a.app_path,a.source,a.status,a.layout,
    a.keep_releases,a.is_static,a.ssl_enabled,a.backup_before_update,a.zero_downtime,
    d.domain,d.kind,d.enabled,d.certificate
    FROM apps AS a
    JOIN domains AS d ON d.app_id=a.id AND d.id=a.id
    JOIN projects AS p ON p.id=a.project_id
    JOIN teams AS t ON t.id=p.team_id
    JOIN environments AS e ON e.id=a.environment_id AND e.project_id=p.id
    WHERE typeof(a.domain)='text' AND typeof(d.domain)='text'
      AND typeof(a.created_at)='text' AND typeof(d.created_at)='text'
    ORDER BY a.id`

func verifyStatic(ctx context.Context, db *sql.DB, v *demoRevision) error {
	var check string
	var n, names, marker int64
	if db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check) != nil || check != "ok" ||
		db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM apps),(SELECT count(*) FROM domains),
        (SELECT count(*) FROM demo_static_v2 WHERE id=1)`).Scan(&n, &names, &marker) != nil ||
		marker != 1 || n != names || n >= maxBackups {
		return errDemo
	}
	if n != 0 {
		var seq int64
		if db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_sequence WHERE name IN ('apps','domains')
            AND typeof(seq)='integer' AND seq=?`, n).Scan(&seq) != nil || seq != 2 {
			return errDemo
		}
	}
	rows, err := db.QueryContext(ctx, staticInventory)
	if err != nil {
		return errDemo
	}
	defer rows.Close()
	for rows.Next() {
		var row appshape.Record
		var o appshape.Owner
		var id int64
		var at, primaryAt string
		if rows.Scan(&id, &row.Domain, &at, &primaryAt, &o.Team, &o.Project, &o.Environment, &o.TeamID, &o.ProjectID,
			&o.EnvironmentID, &o.ProjectTeamID, &o.EnvironmentProjectID, &row.ProjectID, &row.EnvironmentID,
			&row.AppType, &row.AppPath, &row.Source, &row.Status, &row.Layout, &row.KeepReleases, &row.IsStatic,
			&row.SSLEnabled, &row.BackupBeforeUpdate, &row.ZeroDowntime, &row.Primary.Domain, &row.Primary.Kind,
			&row.Primary.Enabled, &row.Primary.Certificate) != nil || id != int64(len(v.apps)+1) {
			return errDemo
		}
		spec := appshape.Creation{Team: o.Team, Project: o.Project, Environment: o.Environment, Domain: row.Domain}
		expected, err := spec.Bind(o)
		created, primary := fixtureTimes(id)
		if err != nil || row != expected || created != at || primary != primaryAt {
			return errDemo
		}
		v.apps = append(v.apps, row)
	}
	if rows.Err() != nil || int64(len(v.apps)) != n {
		return errDemo
	}
	return nil
}
