// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package freshschema

import (
	"context"
	"database/sql"
	"reflect"
	"time"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

// MoveRecord describes two independent committed moves in a discarded memory
// database. Restored means logical row equality, not a production undo facility.
type MoveRecord struct {
	From     MovePlacement `json:"from"`
	To       MovePlacement `json:"to"`
	Moved    MoveCounts    `json:"moved"`
	Undone   MoveCounts    `json:"undone"`
	Restored bool          `json:"restored"`
}

type MovePlacement struct {
	TeamID        int64 `json:"team_id"`
	ProjectID     int64 `json:"project_id"`
	EnvironmentID int64 `json:"environment_id"`
}

type MoveCounts struct {
	Apps            int64 `json:"apps"`
	Sites           int64 `json:"sites"`
	Databases       int64 `json:"databases"`
	BackupSchedules int64 `json:"backup_schedules"`
}

func moveOrigin() appshape.Creation {
	return appshape.Creation{Domain: "shop.example.test", Team: "default", Project: "shop", Environment: "staging"}
}

func moveDestination(req appshape.Creation) bool {
	return req.Domain == "shop.example.test" && req.Team == "default" &&
		(req.Project == "shop" || req.Project == "default") && req.Environment == "production"
}

// Only checkedMemory's exclusive, newly bootstrapped connection is eligible.
// No owner, source rows, statement or application identifier comes from a store.
func moveStore(ctx context.Context, c *sql.Conn, target appshape.Creation) (MoveRecord, error) {
	if !moveDestination(target) || !prepareMove(ctx, c) {
		return MoveRecord{}, ErrCheck
	}
	before, ok := moveRows(ctx, c)
	if !ok {
		return MoveRecord{}, ErrCheck
	}
	r, err := moveStep(ctx, c, moveOrigin(), target)
	if err != nil {
		return MoveRecord{}, ErrCheck
	}
	back, err := moveStep(ctx, c, target, moveOrigin())
	if err != nil || back.From != r.To || back.To != r.From || back.Moved != r.Moved {
		return MoveRecord{}, ErrCheck
	}
	after, ok := moveRows(ctx, c)
	if !ok || !reflect.DeepEqual(before, after) || ctx.Err() != nil {
		return MoveRecord{}, ErrCheck
	}
	r.Undone, r.Restored = back.Moved, true
	return r, nil
}

// Include every column of every populated table in this fixed synthetic
// fixture, including timestamps, the role catalogue and SQLite sequences.
func moveRows(ctx context.Context, c *sql.Conn) ([][][]any, bool) {
	var result [][][]any
	for _, table := range [...]string{
		"schema_version", "teams", "projects", "environments", "roles", "sqlite_sequence",
		"apps", "domains", "sites", "databases", "backup_schedules",
	} {
		data, err := readRows(ctx, c, "SELECT * FROM main."+table+" ORDER BY rowid")
		if err != nil || len(data) == 0 {
			return nil, false
		}
		result = append(result, data)
	}
	return result, true
}

// Seed one direct preview, an unrelated owner and a preview of the preview.
// The fifth schedule deliberately names an alias of the parent, not an app.
func prepareMove(ctx context.Context, c *sql.Conn) bool {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	r, err := trialStoreAt(ctx, c, moveOrigin(), at)
	if err != nil || r.AppID != 1 || r.PrimaryID != 1 || r.ProjectID != 2 || r.EnvironmentID != 3 || r.TeamID != 1 {
		return false
	}
	return moveTx(ctx, c, func() bool {
		const app = `INSERT INTO main.apps(domain,app_type,source,app_path,ssl_enabled,is_static,env_secret_marks,
			preview_parent,created_at,updated_at,project_id,environment_id)
			SELECT ?,app_type,source,app_path,ssl_enabled,is_static,env_secret_marks,?,created_at,updated_at,?,?
			FROM main.apps WHERE id=1`
		const domain = `INSERT INTO main.domains(app_id,domain,kind,created_at)
			SELECT ?,?,?,created_at FROM main.domains WHERE id=1`
		for i, row := range [...]struct {
			name, parent string
			project, env int
		}{
			{"preview.example.test", "shop.example.test", 2, 3},
			{"other.example.test", "", 1, 1},
			{"child.example.test", "preview.example.test", 2, 3},
		} {
			id := int64(i + 2)
			parent := sql.NullString{String: row.parent, Valid: row.parent != ""}
			if trialInsert(ctx, c, app, row.name, parent, row.project, row.env) != id ||
				trialInsert(ctx, c, domain, id, row.name, "primary") != id {
				return false
			}
		}
		if trialInsert(ctx, c, domain, 1, "alias.example.test", "alias") != 5 {
			return false
		}
		for _, q := range [...]string{
			`INSERT INTO main.sites(app_id,domain,config_path,created_at,updated_at,project_id,environment_id)
				SELECT id,'site-'||domain,'',created_at,updated_at,project_id,environment_id FROM main.apps ORDER BY id`,
			`INSERT INTO main.databases(app_id,name,engine,created_at,updated_at,project_id,environment_id)
				SELECT id,'db'||id,'sqlite',created_at,updated_at,project_id,environment_id FROM main.apps ORDER BY id`,
			`INSERT INTO main.backup_schedules(app_domain,schedule,created_at,updated_at,project_id,environment_id)
				SELECT d.domain,'daily',d.created_at,d.created_at,a.project_id,a.environment_id
				FROM main.domains d JOIN main.apps a ON a.id=d.app_id ORDER BY d.id`,
		} {
			if _, err := c.ExecContext(ctx, q); err != nil {
				return false
			}
		}
		p, ok := moveOwner(ctx, c, moveOrigin())
		// 15 bootstrap/trial changes + 3 apps, 4 domains, 4 sites, 4 databases and 5 schedules.
		return ok && moveMatches(ctx, c, p) && moveChanges(ctx, c) == 35
	})
}

func moveTx(ctx context.Context, c *sql.Conn, apply func() bool) bool {
	if ctx == nil || ctx.Err() != nil || c == nil || !autoCommit(c, true) || !trialMemory(ctx, c) {
		return false
	}
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return false
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = c.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if !autoCommit(c, false) || fingerprint(ctx, c) != structureSHA256 || !apply() ||
		ctx.Err() != nil || !autoCommit(c, false) {
		return false
	}
	_, err := c.ExecContext(ctx, "COMMIT")
	committed = err == nil && autoCommit(c, true)
	return committed
}

// Resolve both chains by name inside the write transaction. Even a valid but
// reassigned slug or an environment belonging to another project is refused.
func moveOwner(ctx context.Context, c *sql.Conn, req appshape.Creation) (MovePlacement, bool) {
	var p MovePlacement
	ok := trialOne(ctx, c, `SELECT t.id,p.id,e.id FROM main.teams t
		JOIN main.projects p ON p.team_id=t.id JOIN main.environments e ON e.project_id=p.id
		WHERE t.slug=? AND p.slug=? AND e.slug=?`,
		[]any{req.Team, req.Project, req.Environment}, &p.TeamID, &p.ProjectID, &p.EnvironmentID)
	switch {
	case req == moveOrigin():
		return p, ok && p == (MovePlacement{1, 2, 3})
	case moveDestination(req) && req.Project == "shop":
		return p, ok && p == (MovePlacement{1, 2, 2})
	case moveDestination(req):
		return p, ok && p == (MovePlacement{1, 1, 1})
	}
	return MovePlacement{}, false
}

// Require a complete one-to-one cohort, not just equal counts. The aliases,
// unrelated app and grandchild remain at their original placements even when
// moving to the unrelated app's project. No accounts or grants are seeded.
func moveMatches(ctx context.Context, c *sql.Conn, p MovePlacement) bool {
	const q = `WITH expected(id,domain,parent,project_id,environment_id) AS (
		VALUES (1,'shop.example.test',NULL,?1,?2),
		       (2,'preview.example.test','shop.example.test',?1,?2),
		       (3,'other.example.test',NULL,1,1),
		       (4,'child.example.test','preview.example.test',2,3))
		SELECT count(*)=4
			AND (SELECT count(*) FROM main.apps)=4 AND (SELECT count(*) FROM main.domains)=5
			AND (SELECT count(*) FROM main.sites)=4 AND (SELECT count(*) FROM main.databases)=4
			AND (SELECT count(*) FROM main.backup_schedules)=5
			AND EXISTS (SELECT 1 FROM main.domains d JOIN main.backup_schedules b ON b.app_domain=d.domain
				WHERE d.id=5 AND d.app_id=1 AND d.domain='alias.example.test' AND d.kind='alias'
				AND b.project_id=2 AND b.environment_id=3)
			AND (SELECT count(*) FROM main.roles)=6 AND NOT EXISTS (SELECT 1 FROM main.accounts)
			AND NOT EXISTS (SELECT 1 FROM main.account_roles) AND NOT EXISTS (SELECT 1 FROM main.team_members)
			AND NOT EXISTS (SELECT 1 FROM main.access_bindings) AND NOT EXISTS (SELECT 1 FROM main.deployments)
		FROM expected x JOIN main.apps a ON a.id=x.id AND a.domain=x.domain AND a.preview_parent IS x.parent
		JOIN main.domains d ON d.app_id=a.id AND d.id=a.id AND d.domain=a.domain AND d.kind='primary' AND d.enabled=1
		JOIN main.sites s ON s.app_id=a.id AND s.id=a.id AND s.domain='site-'||a.domain
		JOIN main.databases db ON db.app_id=a.id AND db.id=a.id AND db.name='db'||a.id
		JOIN main.backup_schedules b ON b.app_domain=d.domain
		WHERE (a.project_id,a.environment_id)=(x.project_id,x.environment_id)
		  AND (s.project_id,s.environment_id)=(x.project_id,x.environment_id)
		  AND (db.project_id,db.environment_id)=(x.project_id,x.environment_id)
		  AND (b.project_id,b.environment_id)=(x.project_id,x.environment_id)`
	var ok bool
	return p.TeamID == 1 && c.QueryRowContext(ctx, q, p.ProjectID, p.EnvironmentID).Scan(&ok) == nil && ok &&
		c.QueryRowContext(ctx, "PRAGMA main.foreign_key_check").Scan() == sql.ErrNoRows
}

func moveChanges(ctx context.Context, c *sql.Conn) int64 {
	var n int64
	if c.QueryRowContext(ctx, "SELECT total_changes()").Scan(&n) != nil {
		return -1
	}
	return n
}

// TeamStore.move_app (7dc982b8) updates one generation only. Sites/databases
// follow app IDs; schedules follow app primary names, never domain aliases.
// The constrained trial additionally refuses pre-existing mixed ownership.
func moveStep(ctx context.Context, c *sql.Conn, from, to appshape.Creation) (MoveRecord, error) {
	var r MoveRecord
	if !(from == moveOrigin() && moveDestination(to) || to == moveOrigin() && moveDestination(from)) {
		return MoveRecord{}, ErrCheck
	}
	done := moveTx(ctx, c, func() bool {
		var ok bool
		if r.From, ok = moveOwner(ctx, c, from); !ok || !moveMatches(ctx, c, r.From) {
			return false
		}
		if r.To, ok = moveOwner(ctx, c, to); !ok || r.From.TeamID != r.To.TeamID {
			return false
		}
		before := moveChanges(ctx, c)
		if before < 0 {
			return false
		}
		var appID int64
		if !trialOne(ctx, c, `SELECT a.id FROM main.apps a JOIN main.domains d
			ON d.app_id=a.id AND d.domain=a.domain AND d.kind='primary' AND d.enabled=1
			WHERE a.domain=? AND a.project_id=? AND a.environment_id=? AND a.preview_parent IS NULL`,
			[]any{from.Domain, r.From.ProjectID, r.From.EnvironmentID}, &appID) || appID != 1 {
			return false
		}
		const cohort = " FROM main.apps WHERE id=? OR preview_parent=?)"
		for _, step := range [...]struct {
			q string
			n *int64
		}{
			{"UPDATE main.apps SET project_id=?,environment_id=? WHERE id=? OR preview_parent=?", &r.Moved.Apps},
			{"UPDATE main.sites SET project_id=?,environment_id=? WHERE app_id IN (SELECT id" + cohort, &r.Moved.Sites},
			{"UPDATE main.databases SET project_id=?,environment_id=? WHERE app_id IN (SELECT id" + cohort, &r.Moved.Databases},
			{"UPDATE main.backup_schedules SET project_id=?,environment_id=? WHERE app_domain IN (SELECT domain" + cohort, &r.Moved.BackupSchedules},
		} {
			result, err := c.ExecContext(ctx, step.q, r.To.ProjectID, r.To.EnvironmentID, appID, from.Domain)
			if err != nil {
				return false
			}
			if *step.n, err = result.RowsAffected(); err != nil || *step.n != 2 {
				return false
			}
		}
		return moveChanges(ctx, c) == before+8 && moveMatches(ctx, c, r.To)
	})
	if !done || !moveMatches(ctx, c, r.To) || ctx.Err() != nil {
		return MoveRecord{}, ErrCheck
	}
	return r, nil
}
