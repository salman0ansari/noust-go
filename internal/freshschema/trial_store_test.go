// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package freshschema

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/appshape"
)

func trialStoreDB(t *testing.T) *sql.Conn {
	t.Helper()
	c := memory(t)
	if got, err := check(context.Background(), c); err != nil || got != expected {
		t.Fatal("initial catalogue failed")
	}
	return c
}

func trialStoreRequest() appshape.Creation {
	return appshape.Creation{Domain: "shop.example.test", Team: "default", Project: "shop", Environment: "staging"}
}

// Matches Python 7dc982b8 TeamStore.create_project, create_environment and
// NoustStore.create_app on the complete schema with a synthetic UTC clock.
func TestTrialStorePython(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for _, env := range []string{"production", "staging"} {
		t.Run(env, func(t *testing.T) {
			ctx := context.Background()
			c := trialStoreDB(t)
			req := trialStoreRequest()
			req.Environment = env
			roles := rows(t, c, "SELECT * FROM roles ORDER BY rowid")
			got, err := trialStoreAt(ctx, c, req, at)
			want := TrialRecord{TeamID: 1, ProjectID: 2, ProductionID: 2, EnvironmentID: 2, AppID: 1, PrimaryID: 1, PrimaryEnabled: true, AppType: "static", StoredStatus: "unknown"}
			if env == "staging" {
				want.EnvironmentID = 3
				want.AdditionalEnvironment = true
			}
			if err != nil || got != want {
				t.Fatalf("trial receipt: %+v %v", got, err)
			}
			if !reflect.DeepEqual(roles, rows(t, c, "SELECT * FROM roles ORDER BY rowid")) ||
				!trialConsistent(ctx, c, want.AdditionalEnvironment) || !autoCommit(c, true) {
				t.Fatal("grant, structure or foreign key changes")
			}
			wantEnvs := [][]any{{int64(2), int64(2), "production", "Production", 1767323045.123456, nil}}
			if env == "staging" {
				wantEnvs = append(wantEnvs, []any{int64(3), int64(2), "staging", "staging", 1767323045.123456, nil})
			}
			if !reflect.DeepEqual(rows(t, c, "SELECT * FROM environments WHERE project_id=2 ORDER BY id"), wantEnvs) ||
				!reflect.DeepEqual(rows(t, c, "SELECT * FROM projects WHERE id=2"), [][]any{{int64(2), int64(1), "shop", "shop", 1767323045.123456, nil}}) {
				t.Fatal("project or environments differ")
			}
			const stamp = "2026-01-02T03:04:05.123456"
			// Compare the public fields and empty metadata, not credential material.
			app := rows(t, c, `SELECT id,domain,app_type,source,app_path,webserver,ssl_enabled,status,is_static,env_vars,
				layout,keep_releases,persistent_paths,zero_downtime,env_secret_marks,created_at,updated_at,
				backup_before_update,project_id,environment_id FROM apps
				WHERE branch IS NULL AND port IS NULL AND memory_max_mb IS NULL AND cpu_quota_percent IS NULL
				AND tasks_max IS NULL AND health_path IS NULL AND health_expect IS NULL AND health_timeout IS NULL
				AND active_color IS NULL AND drain_seconds IS NULL AND github_installation_id IS NULL
				AND preview_parent IS NULL AND deployed_at IS NULL AND compose_project IS NULL
				AND site_name IS NULL AND follow_tags IS NULL AND identity IS NULL`)
			if hash(t, app) != hash(t, [][]any{{1, req.Domain, "static", "", "", "nginx", 0, "unknown", 1, "{}", "inplace", 5, "[]", 0, "{}", stamp, stamp, 1, 2, want.EnvironmentID}}) {
				t.Fatal("static app differs")
			}
			if hash(t, rows(t, c, "SELECT * FROM domains")) != hash(t, [][]any{{1, 1, req.Domain, "primary", "2026-01-02T03:04:05+00:00", nil, 1, "shared"}}) {
				t.Fatal("primary row differs")
			}
			if hash(t, rows(t, c, "SELECT name,seq FROM sqlite_sequence ORDER BY rowid")) != hash(t, [][]any{{"teams", 1}, {"projects", 2}, {"environments", want.EnvironmentID}, {"apps", 1}, {"domains", 1}}) {
				t.Fatal("sequence mismatch")
			}
			if got, err := trialStore(ctx, c, req); got != (TrialRecord{}) || err != ErrCheck {
				t.Fatal("fixture was reused")
			}
		})
	}
}

func assertUnchangedTrial(t *testing.T, c *sql.Conn) {
	t.Helper()
	ctx := context.Background()
	// SQLite total_changes counts rolled-back attempts too. Probe actual
	// contents instead, including the original values of sqlite_sequence.
	if !autoCommit(c, true) || !matchesSeeds(ctx, c) || fingerprint(ctx, c) != structureSHA256 ||
		len(rows(t, c, "PRAGMA main.foreign_key_check")) != 0 {
		t.Fatal("owner, trigger, seed, sequence or transaction state changed")
	}
	for _, table := range []string{"apps", "domains", "accounts", "team_members", "account_roles", "access_bindings", "deployments"} {
		if rows(t, c, "SELECT count(*) FROM "+table)[0][0] != int64(0) {
			t.Fatalf("unexpected rows in %s", table)
		}
	}
}

func TestTrialStoreReject(t *testing.T) {
	c := trialStoreDB(t)
	ctx := context.Background()
	for _, bad := range []appshape.Creation{
		{},
		{Team: "missing", Project: "shop", Environment: "production", Domain: "shop.test"},
		{Team: "default", Project: "default", Environment: "staging", Domain: "shop.test"},
		{Team: "default", Project: "shop", Environment: "production", Domain: "example.com"},
		{Team: "default", Project: "shop", Environment: "production", Domain: "UPPER.test"},
		{Team: "default", Project: "shop", Environment: "production", Domain: "shop.test:80"},
		{Team: "default", Project: "shop", Environment: "", Domain: "shop.test"},
		{Team: "default", Project: "shop", Environment: "stage/test", Domain: "shop.test"},
		{Team: "default", Project: "-shop", Environment: "production", Domain: "shop.test"},
		{Team: "default", Project: "", Environment: "production", Domain: "shop.test"},
	} {
		if got, err := trialStore(ctx, c, bad); got != (TrialRecord{}) || err != ErrCheck {
			t.Fatal("accepted malformed, absent or conflicting placement")
		}
	}
	var id int64
	if trialOne(ctx, c, "SELECT 1 UNION ALL SELECT 2", nil, &id) || trialOne(ctx, c, "SELECT 1 WHERE false", nil, &id) {
		t.Fatal("non-unique owner accepted")
	}
	assertUnchangedTrial(t, c)
	exec(t, c, "BEGIN IMMEDIATE")
	if got, err := trialStore(ctx, c, trialStoreRequest()); got != (TrialRecord{}) || err != ErrCheck {
		t.Fatal("adopted existing transaction")
	}
	exec(t, c, "ROLLBACK")
	assertUnchangedTrial(t, c)
}

func TestTrialStoreRequiresPrivatePristineInventory(t *testing.T) {
	for name, setup := range map[string]string{
		"disabled FK":           "PRAGMA foreign_keys=OFF",
		"temp shadow":           "CREATE TEMP TABLE scratch(id INTEGER)",
		"missing owner":         "DELETE FROM teams WHERE id=1",
		"changed owner trigger": "DROP TRIGGER trg_apps_environment_insert",
		"legacy reservation":    "INSERT INTO apps(domain,app_path) VALUES('shop.example.test','')",
		"disabled alias": `INSERT INTO apps(domain,app_path) VALUES('other.example.test','');
			INSERT INTO domains(app_id,domain,kind,enabled) VALUES(1,'shop.example.test','alias',0)`,
		"redirect": `INSERT INTO apps(domain,app_path) VALUES('other.example.test','');
			INSERT INTO domains(app_id,domain,kind) VALUES(1,'shop.example.test','redirect')`,
	} {
		t.Run(name, func(t *testing.T) {
			c := trialStoreDB(t)
			exec(t, c, setup)
			before := rows(t, c, "SELECT total_changes()")
			if got, err := trialStore(context.Background(), c, trialStoreRequest()); got != (TrialRecord{}) || err != ErrCheck {
				t.Fatal("accepted altered or occupied inventory")
			}
			if !reflect.DeepEqual(before, rows(t, c, "SELECT total_changes()")) || !autoCommit(c, true) {
				t.Fatal("wrote to a refused inventory")
			}
		})
	}
}

func TestTrialStoreOwnershipGuards(t *testing.T) {
	c := trialStoreDB(t)
	ctx := context.Background()
	if _, err := trialStore(ctx, c, trialStoreRequest()); err != nil {
		t.Fatal(err)
	}
	exec(t, c, "BEGIN IMMEDIATE")
	// The default and new project both have a production environment.
	// Cross-project references must fail in the actual v18 schema.
	for q, want := range map[string]sqlite3.ErrNoExtended{
		"UPDATE apps SET environment_id=1 WHERE id=1":                                                sqlite3.ErrConstraintTrigger,
		"INSERT INTO apps(domain,app_path,project_id,environment_id) VALUES('mismatch.test','',1,3)": sqlite3.ErrConstraintTrigger,
		"INSERT INTO domains(app_id,domain,kind) VALUES(99,'missing.test','alias')":                  sqlite3.ErrConstraintForeignKey,
		"INSERT INTO domains(app_id,domain,kind) VALUES(1,'duplicate.test','primary')":               sqlite3.ErrConstraintUnique,
	} {
		_, err := c.ExecContext(ctx, q)
		var e sqlite3.Error
		if !errors.As(err, &e) || e.ExtendedCode != want {
			t.Fatalf("expected SQLite rejection %d, got %v", want, err)
		}
	}
	exec(t, c, "ROLLBACK")
	if r, ok := trialReadback(ctx, c, trialStoreRequest()); !ok || r.ProjectID != 2 || r.EnvironmentID != 3 {
		t.Fatal("original ownership changed")
	}
}

func TestTrialStoreRollback(t *testing.T) {
	for _, point := range []string{"project", "production", "additional", "application", "primary", "ignored primary", "cancel", "commit", "ignored commit"} {
		t.Run(point, func(t *testing.T) {
			c := trialStoreDB(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injected, envInserts := false, 0
			if err := c.Raw(func(dc any) error {
				dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, _, _ string) int {
					match := false
					if op == sqlite3.SQLITE_INSERT {
						switch name {
						case "projects":
							match = point == "project"
						case "environments":
							envInserts++
							match = point == "production" && envInserts == 1 || point == "additional" && envInserts == 2
						case "apps":
							match = point == "application"
						case "domains":
							match = point == "primary" || point == "ignored primary" || point == "cancel"
						}
					}
					if op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT" {
						match = point == "commit" || point == "ignored commit"
					}
					if !match {
						return sqlite3.SQLITE_OK
					}
					injected = true
					switch point {
					case "cancel":
						cancel()
						return sqlite3.SQLITE_OK
					case "ignored primary", "ignored commit":
						return sqlite3.SQLITE_IGNORE
					default:
						return sqlite3.SQLITE_DENY
					}
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			got, err := trialStore(ctx, c, trialStoreRequest())
			if !injected || got != (TrialRecord{}) || err != ErrCheck {
				t.Fatalf("injected=%v result=%+v err=%v", injected, got, err)
			}
			if err := c.Raw(func(dc any) error { dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil); return nil }); err != nil {
				t.Fatal(err)
			}
			assertUnchangedTrial(t, c)
		})
	}
}
