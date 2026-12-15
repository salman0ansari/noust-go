// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package freshschema

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/appshape"
)

func moveTestTarget(project string) appshape.Creation {
	return appshape.Creation{Domain: "shop.example.test", Team: "default", Project: project, Environment: "production"}
}

func moveTestDB(t *testing.T) *sql.Conn {
	t.Helper()
	c := trialStoreDB(t)
	if !prepareMove(context.Background(), c) || !autoCommit(c, true) {
		t.Fatal("fixture setup failed")
	}
	return c
}

// Independently compare all columns before and after a committed move.
// Only two known identities per table may differ, in exactly two columns.
func moveTestSnapshot(t *testing.T, c *sql.Conn, dest MovePlacement) map[string][][]any {
	t.Helper()
	state := map[string][][]any{}
	for _, name := range []string{"apps", "sites", "databases", "backup_schedules", "domains",
		"schema_version", "teams", "projects", "environments", "roles", "sqlite_sequence"} {
		data := rows(t, c, "SELECT * FROM main."+name+" ORDER BY rowid")
		state[name] = data
		if dest == (MovePlacement{}) {
			continue
		}
		switch name {
		case "apps", "sites", "databases", "backup_schedules":
			columns := map[string]int{}
			for i, column := range rows(t, c, "PRAGMA main.table_info("+name+")") {
				columns[column[1].(string)] = i
			}
			for _, row := range data {
				switch row[0] {
				case int64(1), int64(2), "shop.example.test", "preview.example.test":
					row[columns["project_id"]] = dest.ProjectID
					row[columns["environment_id"]] = dest.EnvironmentID
				}
			}
		}
	}
	return state
}

func TestMoveStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	n := MoveCounts{Apps: 2, Sites: 2, Databases: 2, BackupSchedules: 2}
	for project, p := range map[string]MovePlacement{"shop": {1, 2, 2}, "default": {1, 1, 1}} {
		t.Run(project, func(t *testing.T) {
			target := moveTestTarget(project)
			c := trialStoreDB(t)
			initialRoles := rows(t, c, "SELECT * FROM roles ORDER BY rowid")
			got, err := moveStore(ctx, c, target)
			want := MoveRecord{From: MovePlacement{1, 2, 3}, To: p, Moved: n, Undone: n, Restored: true}
			if err != nil || got != want || !autoCommit(c, true) || moveChanges(ctx, c) != 51 {
				t.Fatalf("round trip: %+v, %v, total %d", got, err, moveChanges(ctx, c))
			}
			if !reflect.DeepEqual(initialRoles, rows(t, c, "SELECT * FROM roles ORDER BY rowid")) ||
				rows(t, c, `SELECT (SELECT count(*) FROM accounts)+(SELECT count(*) FROM account_roles)
					+(SELECT count(*) FROM access_bindings)+(SELECT count(*) FROM team_members)
					+(SELECT count(*) FROM deployments)`)[0][0] != int64(0) ||
				fingerprint(ctx, c) != structureSHA256 || len(rows(t, c, "PRAGMA foreign_key_check")) != 0 {
				t.Fatal("unexpected account, grant, deployment, catalogue or foreign key change")
			}
			if again, err := moveStore(ctx, c, target); err != ErrCheck || again != (MoveRecord{}) || moveChanges(ctx, c) != 51 {
				t.Fatal("adopted a previously used fixture")
			}

			c = moveTestDB(t)
			before := moveTestSnapshot(t, c, MovePlacement{})
			after := moveTestSnapshot(t, c, p)
			if len(before["apps"]) != 4 || len(before["domains"]) != 5 || len(before["sites"]) != 4 ||
				len(before["databases"]) != 4 || len(before["backup_schedules"]) != 5 {
				t.Fatal("wrong seed cardinalities")
			}
			for _, name := range []string{"apps", "sites", "databases", "backup_schedules"} {
				stamp := "2026-01-02T03:04:05.123456"
				if name == "backup_schedules" {
					stamp = "2026-01-02T03:04:05+00:00"
				}
				for _, row := range rows(t, c, "SELECT created_at,updated_at FROM "+name) {
					if row[0] != stamp || row[1] != stamp {
						t.Fatalf("unexpected synthetic timestamp in %s", name)
					}
				}
			}
			forward, err := moveStep(ctx, c, trialStoreRequest(), target)
			if err != nil || forward != (MoveRecord{From: want.From, To: p, Moved: n}) ||
				!reflect.DeepEqual(moveTestSnapshot(t, c, MovePlacement{}), after) || !autoCommit(c, true) ||
				moveChanges(ctx, c) != 43 {
				t.Fatal("committed forward rows differ, including canaries or timestamps")
			}
			reverse, err := moveStep(ctx, c, target, trialStoreRequest())
			if err != nil || reverse != (MoveRecord{From: p, To: want.From, Moved: n}) ||
				!reflect.DeepEqual(moveTestSnapshot(t, c, MovePlacement{}), before) || !autoCommit(c, true) ||
				moveChanges(ctx, c) != 51 {
				t.Fatal("reverse failed to restore exact logical state")
			}
		})
	}
}

func TestMoveStoreRefusesSelectors(t *testing.T) {
	c := trialStoreDB(t)
	ctx := context.Background()
	for _, req := range []appshape.Creation{
		{}, trialStoreRequest(), moveTestTarget(""), moveTestTarget("missing"),
		{Domain: "alias.example.test", Team: "default", Project: "shop", Environment: "production"},
		{Domain: "preview.example.test", Team: "default", Project: "shop", Environment: "production"},
		{Domain: "absent.example.test", Team: "default", Project: "shop", Environment: "production"},
		{Domain: "shop.example.test", Team: "missing", Project: "shop", Environment: "production"},
		{Domain: "shop.example.test", Team: "default", Project: "shop", Environment: "missing"},
		{Domain: "shop.example.test", Team: "default", Project: "default", Environment: "staging"},
	} {
		if r, err := moveStore(ctx, c, req); err != ErrCheck || r != (MoveRecord{}) {
			t.Fatal("noncanonical target accepted")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, bad := range []context.Context{nil, cancelled} {
		if got, err := moveStore(bad, c, moveTestTarget("default")); err != ErrCheck || got != (MoveRecord{}) {
			t.Fatal("nil or cancelled context accepted")
		}
	}
	exec(t, c, "BEGIN IMMEDIATE")
	if r, err := moveStore(ctx, c, moveTestTarget("default")); err != ErrCheck || r != (MoveRecord{}) || !autoCommit(c, false) {
		t.Fatal("adopted or closed a pre-existing transaction")
	}
	exec(t, c, "ROLLBACK")
	if moveChanges(ctx, c) != 10 {
		t.Fatal("invalid target seeded data")
	}
	assertUnchangedTrial(t, c)
}

func TestMoveStepRejectsMixedOwnership(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]string{
		"parent":           "UPDATE apps SET project_id=1,environment_id=1 WHERE id=1",
		"preview":          "UPDATE apps SET environment_id=2 WHERE id=2",
		"third preview":    "UPDATE apps SET preview_parent='shop.example.test' WHERE id=4",
		"wrong parent":     "UPDATE apps SET preview_parent=NULL WHERE id=2",
		"primary":          "UPDATE domains SET kind='alias' WHERE id=2",
		"site":             "UPDATE sites SET environment_id=2 WHERE id=1",
		"database":         "UPDATE databases SET environment_id=2 WHERE id=2",
		"swapped links":    "UPDATE sites SET app_id=3-app_id WHERE id IN (1,2)",
		"missing schedule": "DELETE FROM backup_schedules WHERE app_domain='preview.example.test'",
		"schedule":         "UPDATE backup_schedules SET environment_id=2 WHERE app_domain='shop.example.test'",
		"missing target":   "UPDATE environments SET slug='other' WHERE id=1",
		"wrong project":    "UPDATE environments SET slug='other' WHERE id=2; UPDATE environments SET project_id=2 WHERE id=1",
		"wrong team":       "INSERT INTO teams(slug,name,created_at) VALUES('other','other',1); UPDATE projects SET team_id=2 WHERE id=1",
		"wrong id":         "UPDATE environments SET slug='other' WHERE id=1; INSERT INTO environments(project_id,slug,name,created_at) VALUES(1,'production','Production',1)",
		"missing guard":    "DROP TRIGGER trg_sites_environment_update",
		"disabled FK":      "PRAGMA foreign_keys=OFF",
	} {
		t.Run(name, func(t *testing.T) {
			c := moveTestDB(t)
			exec(t, c, setup)
			before, changes := moveTestSnapshot(t, c, MovePlacement{}), moveChanges(ctx, c)
			if r, err := moveStep(ctx, c, trialStoreRequest(), moveTestTarget("default")); err != ErrCheck || r != (MoveRecord{}) ||
				!autoCommit(c, true) || changes != moveChanges(ctx, c) || !reflect.DeepEqual(before, moveTestSnapshot(t, c, MovePlacement{})) {
				t.Fatal("accepted or wrote to an inconsistent move")
			}
		})
	}
}

func TestMoveStepRollsBack(t *testing.T) {
	for _, point := range []string{"begin", "ignored begin", "apps", "sites", "databases", "backup_schedules",
		"ignored environment", "cancel", "commit", "ignored commit", "reverse schedule"} {
		t.Run(point, func(t *testing.T) {
			c := moveTestDB(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			from, to := trialStoreRequest(), moveTestTarget("shop")
			if point == "reverse schedule" {
				if _, err := moveStep(ctx, c, from, to); err != nil {
					t.Fatal(err)
				}
				from, to = to, from
			}
			before := moveTestSnapshot(t, c, MovePlacement{})
			injected := false
			if err := c.Raw(func(dc any) error {
				dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, field, _ string) int {
					match := op == sqlite3.SQLITE_UPDATE && name == point
					if op == sqlite3.SQLITE_TRANSACTION {
						match = name == "BEGIN" && (point == "begin" || point == "ignored begin") ||
							name == "COMMIT" && (point == "commit" || point == "ignored commit")
					}
					if op == sqlite3.SQLITE_UPDATE && name == "backup_schedules" && field == "environment_id" {
						match = match || point == "cancel" || point == "ignored environment" || point == "reverse schedule"
					}
					if !match {
						return sqlite3.SQLITE_OK
					}
					injected = true
					switch point {
					case "cancel":
						cancel()
						return sqlite3.SQLITE_OK
					case "ignored begin", "ignored environment", "ignored commit":
						return sqlite3.SQLITE_IGNORE
					default:
						return sqlite3.SQLITE_DENY
					}
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r, err := moveStep(ctx, c, from, to)
			if err := c.Raw(func(dc any) error { dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil); return nil }); err != nil {
				t.Fatal(err)
			}
			if !injected || err != ErrCheck || r != (MoveRecord{}) || !autoCommit(c, true) ||
				!reflect.DeepEqual(before, moveTestSnapshot(t, c, MovePlacement{})) ||
				len(rows(t, c, "PRAGMA foreign_key_check")) != 0 {
				t.Fatalf("fault was not atomic: injected=%v result=%+v err=%v", injected, r, err)
			}
			if _, err := moveStep(context.Background(), c, from, to); err != nil {
				t.Fatal("failed transaction left the fixture unusable")
			}
		})
	}
}
