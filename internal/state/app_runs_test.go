// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/mattn/go-sqlite3"
)

const runsTable = `CREATE TABLE app_container(app_id INTEGER PRIMARY KEY, method TEXT,
	image TEXT,registry_username TEXT,registry_secret TEXT,build_args TEXT,build_secrets TEXT);`

func runsFixture(t *testing.T, extra string) (*Store, string) {
	t.Helper()
	path := testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(extra); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	return openSnapshot(t, path), path
}

func TestAppRunsReadSet(t *testing.T) {
	s, path := runsFixture(t, runsTable+`
		UPDATE apps SET app_type='container', env_vars='private' WHERE id=2;
		INSERT INTO app_container VALUES(2,'image','private','private','private','private','private');
		CREATE TABLE releases(app_id INTEGER, id TEXT, status TEXT);
		INSERT INTO releases VALUES(2,'private','active');`)
	before := fileDigest(t, path)
	ctx := context.Background()
	// Constrain the one physical handle to the precise projection. Checking
	// the output alone cannot establish that credentials were never fetched.
	allowed := map[string][]string{
		"apps":     {"id", "domain", "project_id", "environment_id", "app_type"},
		"projects": {"id", "team_id"}, "teams": {"id", ""},
		"environments": {"id", "project_id"}, "app_container": {"app_id", "method"},
		"services": {}, "releases": {}, "deployments": {}, "app_tags": {},
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(c any) error {
		c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, column, schema string) int {
			if op == sqlite3.SQLITE_READ && schema == "main" {
				if cols, ok := allowed[table]; ok && !slices.Contains(cols, column) {
					return sqlite3.SQLITE_DENY
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if closeErr := conn.Close(); err != nil || closeErr != nil {
		t.Fatal("authorizer installation failed")
	}
	if err := s.db.QueryRowContext(ctx, "SELECT image FROM app_container").Scan(new(string)); err == nil {
		t.Fatal("fixture authorizer did not prohibit private fields")
	}
	got, err := s.GetAppRuns(ctx, " APP.example.TEST ")
	if err != nil || got.Domain != "app.example.test" || got.Form != "container" || got.Via == nil || *got.Via != "image" || got.Image != nil {
		t.Fatal("incorrect recorded form", err)
	}
	if before != fileDigest(t, path) {
		t.Fatal("snapshot changed")
	}
}

func TestAppRunsSelectedScope(t *testing.T) {
	ctx := context.Background()
	s, _ := runsFixture(t, "")
	got, err := s.GetAppRuns(ctx, "app.example.test")
	if err != nil || got != (AppRuns{Domain: "app.example.test", Form: "server"}) {
		t.Fatal("native app should not require container settings", err)
	}
	for name, expected := range map[string]error{
		"app.example.test:80": ErrInvalidFilter, "https://x.test": ErrInvalidFilter,
		"127.0.0.1": ErrInvalidFilter, "bad\x00name.test": ErrInvalidFilter,
		"missing.example.test": ErrNotFound, "static.example.test": ErrRead,
	} {
		if got, err := s.GetAppRuns(ctx, name); err != expected || got != (AppRuns{}) {
			t.Fatal("unexpected application result", err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := s.GetAppRuns(canceled, "app.example.test"); !errors.Is(err, context.Canceled) || got != (AppRuns{}) {
		t.Fatal("canceled read yielded data")
	}
}

func TestAppRunsBadRecords(t *testing.T) {
	const container = "UPDATE apps SET app_type='container' WHERE id=2;"
	for _, tc := range []struct {
		name, change string
		want         error
	}{
		{"missing team", "DELETE FROM teams", ErrRead},
		{"missing project", "DELETE FROM projects", ErrRead},
		{"missing environment", "DELETE FROM environments", ErrRead},
		{"crossed project", "INSERT INTO projects(id,team_id,slug) VALUES(2,1,'other'); UPDATE environments SET project_id=2", ErrRead},
		{"duplicate spelling", "UPDATE apps SET domain='APP.example.test' WHERE id=1", ErrRead},
		{"unknown kind", "UPDATE apps SET app_type='private' WHERE id=2", ErrRead},
		{"not resolved", "UPDATE apps SET app_type='auto' WHERE id=2", ErrRead},
		{"null kind", "UPDATE apps SET app_type=NULL WHERE id=2", ErrRead},
		{"generated kind", "ALTER TABLE apps DROP COLUMN app_type; ALTER TABLE apps ADD COLUMN app_type TEXT GENERATED ALWAYS AS ('python')", ErrSchema},
		{"missing settings table", container, ErrSchema},
		{"view", container + "CREATE VIEW app_container AS SELECT id AS app_id,domain AS method FROM apps", ErrSchema},
		{"wrong key", container + "CREATE TABLE app_container(app_id INTEGER, method TEXT)", ErrSchema},
		{"generated method", container + "CREATE TABLE app_container(app_id INTEGER PRIMARY KEY,method TEXT GENERATED ALWAYS AS ('image'))", ErrSchema},
		{"null method", container + runsTable + "INSERT INTO app_container(app_id) VALUES(2)", ErrRead},
		{"invalid method", container + runsTable + "INSERT INTO app_container(app_id,method) VALUES(2,'private')", ErrRead},
		{"blob method", container + runsTable + "INSERT INTO app_container(app_id,method) VALUES(2,CAST('image' AS blob))", ErrRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := runsFixture(t, tc.change)
			got, err := s.GetAppRuns(context.Background(), "app.example.test")
			if err != tc.want || got != (AppRuns{}) {
				t.Fatal("unexpectedly accepted or misclassified inconsistent inventory", err)
			}
		})
	}
}
