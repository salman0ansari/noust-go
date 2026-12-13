// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package freshschema

import (
	"context"
	"database/sql"
	"time"

	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/projectshape"
)

// TrialRecord is a joined readback from one disposable transaction, not a
// deployed resource or an identifier in a caller's installation.
type TrialRecord struct {
	TeamID                int64  `json:"team_id"`
	ProjectID             int64  `json:"project_id"`
	ProductionID          int64  `json:"production_id"`
	EnvironmentID         int64  `json:"environment_id"`
	AppID                 int64  `json:"app_id"`
	PrimaryID             int64  `json:"primary_id"`
	AdditionalEnvironment bool   `json:"additional_environment"`
	PrimaryEnabled        bool   `json:"primary_enabled"`
	SSLEnabled            bool   `json:"ssl_enabled"`
	Deployed              bool   `json:"deployed"`
	AppType               string `json:"app_type"`
	StoredStatus          string `json:"stored_status"`
}

// The caller holds the exclusive :memory: connection it just initialized
// with check. Do not expose or reuse it, even when the transaction fails.
func trialStore(ctx context.Context, c *sql.Conn, req appshape.Creation) (TrialRecord, error) {
	return trialStoreAt(ctx, c, req, time.Now().UTC())
}

func trialStoreAt(ctx context.Context, c *sql.Conn, req appshape.Creation, at time.Time) (TrialRecord, error) {
	if ctx == nil || ctx.Err() != nil || c == nil || !req.Valid() || req.Team != "default" || !autoCommit(c, true) {
		return TrialRecord{}, ErrCheck
	}
	// The trial accepts explicit canonical slugs only. The slug is also the
	// display name, except for the built-in Production environment.
	project, err := projectshape.Parse([]string{"project", "create", req.Project, "--team", req.Team, "--slug", req.Project})
	if err != nil {
		return TrialRecord{}, ErrCheck
	}
	extra := req.Environment != projectshape.ProductionSlug
	var env projectshape.Creation
	if extra {
		env, err = projectshape.Parse([]string{"environment", "create", req.Environment, "--team", req.Team, "--project", req.Project, "--slug", req.Environment})
		if err != nil {
			return TrialRecord{}, ErrCheck
		}
	}
	if !trialMemory(ctx, c) {
		return TrialRecord{}, ErrCheck
	}
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return TrialRecord{}, ErrCheck
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = c.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	// Re-pin the empty application inventory and original role catalogue
	// under the write lock. No existing trial or user data may be adopted.
	if !autoCommit(c, false) {
		return TrialRecord{}, ErrCheck
	}
	if _, ok := inspect(ctx, c); !ok {
		return TrialRecord{}, ErrCheck
	}
	var teamID int64
	if !trialOne(ctx, c, `SELECT t.id FROM main.teams t
		WHERE t.slug=? AND NOT EXISTS (SELECT 1 FROM main.projects WHERE team_id=t.id AND slug=?)
		AND NOT EXISTS (SELECT 1 FROM main.apps WHERE domain=?)
		AND NOT EXISTS (SELECT 1 FROM main.domains WHERE domain=?)`,
		[]any{project.Team, project.Slug, req.Domain, req.Domain}, &teamID) || teamID <= 0 {
		return TrialRecord{}, ErrCheck
	}

	// TeamStore._insert_project creates Production with the project's exact
	// stamp and no creator. The trial keeps any extra environment and both
	// application rows in this same transaction as well.
	at = at.UTC().Truncate(time.Microsecond)
	stamp := float64(at.Unix()) + float64(at.Nanosecond())/1e9
	projectID := trialInsert(ctx, c, "INSERT INTO main.projects(team_id,slug,name,created_at) VALUES(?,?,?,?)", teamID, project.Slug, project.Name, stamp)
	if projectID == 0 {
		return TrialRecord{}, ErrCheck
	}
	const insertEnv = "INSERT INTO main.environments(project_id,slug,name,created_at) VALUES(?,?,?,?)"
	productionID := trialInsert(ctx, c, insertEnv, projectID, projectshape.ProductionSlug, projectshape.ProductionName, stamp)
	if productionID == 0 {
		return TrialRecord{}, ErrCheck
	}
	envID := productionID
	if extra {
		envID = trialInsert(ctx, c, insertEnv, projectID, env.Slug, env.Name, stamp)
		if envID == 0 || envID == productionID {
			return TrialRecord{}, ErrCheck
		}
	}

	// Resolve exact selectors back to the numeric chain before binding. An
	// environment slug is not unique outside its project.
	var o appshape.Owner
	if !trialOne(ctx, c, `SELECT t.slug,p.slug,e.slug,t.id,p.id,e.id,p.team_id,e.project_id
		FROM main.teams t JOIN main.projects p ON p.team_id=t.id
		JOIN main.environments e ON e.project_id=p.id
		WHERE t.slug=? AND p.slug=? AND e.slug=?`,
		[]any{req.Team, req.Project, req.Environment}, &o.Team, &o.Project, &o.Environment,
		&o.TeamID, &o.ProjectID, &o.EnvironmentID, &o.ProjectTeamID, &o.EnvironmentProjectID) ||
		o.TeamID != teamID || o.ProjectID != projectID || o.EnvironmentID != envID {
		return TrialRecord{}, ErrCheck
	}
	app, err := req.Bind(o)
	if err != nil {
		return TrialRecord{}, ErrCheck
	}
	// Python's App.to_dict serializes an empty marks map as '{}' rather
	// than SQL NULL. App timestamps are naive; domain times are UTC seconds.
	appTime := at.Format("2006-01-02T15:04:05")
	if at.Nanosecond() != 0 {
		appTime = at.Format("2006-01-02T15:04:05.000000")
	}
	primaryTime := at.Format("2006-01-02T15:04:05-07:00")
	appID := trialInsert(ctx, c, `INSERT INTO main.apps(domain,app_type,source,app_path,status,
		layout,keep_releases,is_static,ssl_enabled,backup_before_update,zero_downtime,
		project_id,environment_id,created_at,updated_at,env_secret_marks)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'{}')`,
		app.Domain, app.AppType, app.Source, app.AppPath, app.Status, app.Layout, app.KeepReleases,
		app.IsStatic, app.SSLEnabled, app.BackupBeforeUpdate, app.ZeroDowntime,
		app.ProjectID, app.EnvironmentID, appTime, appTime)
	if appID == 0 {
		return TrialRecord{}, ErrCheck
	}
	primaryID := trialInsert(ctx, c, "INSERT INTO main.domains(app_id,domain,kind,created_at) VALUES(?,?,?,?)",
		appID, app.Primary.Domain, app.Primary.Kind, primaryTime)
	if primaryID == 0 {
		return TrialRecord{}, ErrCheck
	}

	want := TrialRecord{TeamID: teamID, ProjectID: projectID, ProductionID: productionID, EnvironmentID: envID,
		AppID: appID, PrimaryID: primaryID, AdditionalEnvironment: extra, PrimaryEnabled: app.Primary.Enabled,
		SSLEnabled: app.SSLEnabled, AppType: app.AppType, StoredStatus: app.Status}
	record, ok := trialReadback(ctx, c, req)
	if !ok || record != want || !trialConsistent(ctx, c, extra) || ctx.Err() != nil || !autoCommit(c, false) {
		return TrialRecord{}, ErrCheck
	}
	if _, err := c.ExecContext(ctx, "COMMIT"); err != nil || !autoCommit(c, true) {
		return TrialRecord{}, ErrCheck
	}
	committed = true
	return record, nil
}

func trialReadback(ctx context.Context, c *sql.Conn, req appshape.Creation) (TrialRecord, bool) {
	var r TrialRecord
	ok := trialOne(ctx, c, `SELECT t.id,p.id,prod.id,e.id,a.id,d.id,e.id<>prod.id,
			d.enabled,a.ssl_enabled,a.deployed_at IS NOT NULL,a.app_type,a.status
		FROM main.teams t JOIN main.projects p ON p.team_id=t.id
		JOIN main.environments prod ON prod.project_id=p.id AND prod.slug='production'
		JOIN main.environments e ON e.project_id=p.id
		JOIN main.apps a ON a.project_id=p.id AND a.environment_id=e.id
		JOIN main.domains d ON d.app_id=a.id AND d.domain=a.domain AND d.kind='primary'
		WHERE t.slug=? AND p.slug=? AND e.slug=? AND a.domain=?
			AND p.name=p.slug AND prod.name='Production' AND prod.created_at=p.created_at
			AND (e.id=prod.id OR e.name=e.slug) AND a.is_static=1 AND a.source='' AND a.app_path=''
			AND a.created_at=a.updated_at AND d.port IS NULL AND d.certificate='shared'`,
		[]any{req.Team, req.Project, req.Environment, req.Domain}, &r.TeamID, &r.ProjectID, &r.ProductionID, &r.EnvironmentID,
		&r.AppID, &r.PrimaryID, &r.AdditionalEnvironment, &r.PrimaryEnabled, &r.SSLEnabled, &r.Deployed, &r.AppType, &r.StoredStatus)
	return r, ok
}

func trialConsistent(ctx context.Context, c *sql.Conn, extra bool) bool {
	// Ten check() inserts plus project, production, [extra], app, primary.
	// No other application-row changes (in particular, no role changes).
	changes := 14
	if extra {
		changes++
	}
	var ok bool
	return c.QueryRowContext(ctx, `SELECT total_changes()=?
		AND (SELECT count(*) FROM main.roles)=6
		AND NOT EXISTS (SELECT 1 FROM main.accounts)
		AND NOT EXISTS (SELECT 1 FROM main.account_roles)
		AND NOT EXISTS (SELECT 1 FROM main.access_bindings)
		AND NOT EXISTS (SELECT 1 FROM main.team_members)
		AND NOT EXISTS (SELECT 1 FROM main.deployments)`, changes).Scan(&ok) == nil && ok &&
		fingerprint(ctx, c) == structureSHA256 &&
		c.QueryRowContext(ctx, "PRAGMA main.foreign_key_check").Scan() == sql.ErrNoRows
}

func trialMemory(ctx context.Context, c *sql.Conn) bool {
	// quick_check can initialize SQLite's own blank in-memory temp schema.
	// Never permit temporary objects or an attached database.
	var ok bool
	return c.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM pragma_database_list WHERE seq=0 AND name='main' AND file='')
		AND NOT EXISTS (SELECT 1 FROM pragma_database_list WHERE name NOT IN ('main','temp') OR file<>'')
		AND (SELECT journal_mode FROM pragma_journal_mode)='memory'
		AND (SELECT foreign_keys FROM pragma_foreign_keys)=1
		AND (SELECT temp_store FROM pragma_temp_store)=2
		AND (SELECT ignore_check_constraints FROM pragma_ignore_check_constraints)=0`).Scan(&ok) == nil &&
		ok && c.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM temp.sqlite_schema)").Scan(&ok) == nil && ok
}

func trialOne(ctx context.Context, c *sql.Conn, q string, args []any, dest ...any) bool {
	rows, err := c.QueryContext(ctx, q, args...)
	if err != nil {
		return false
	}
	defer rows.Close()
	return rows.Next() && rows.Scan(dest...) == nil && !rows.Next() && rows.Err() == nil && rows.Close() == nil
}

func trialInsert(ctx context.Context, c *sql.Conn, q string, args ...any) int64 {
	res, err := c.ExecContext(ctx, q, args...)
	if err != nil {
		return 0
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return 0
	}
	id, err := res.LastInsertId()
	if err != nil || id <= 0 {
		return 0
	}
	return id
}
