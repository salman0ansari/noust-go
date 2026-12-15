// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

const serviceApp = "app.example.test"

func serviceFixture(t *testing.T, extra string) string {
	t.Helper()
	ddl, err := os.ReadFile("testdata/service_inventory.sql")
	if err != nil {
		t.Fatal(err)
	}
	return testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(string(ddl) + extra); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRecordedServicesProjection(t *testing.T) {
	ctx := context.Background()
	path := serviceFixture(t, "")
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, path)
	s := openSnapshot(t, path)

	// Output alone cannot tell whether a sensitive column was fetched.
	// Restrict the physical handle to the exact inventory read set.
	allowed := map[string][]string{
		"services":     {"id", "app_id", "name", "enabled", "status", "created_at"},
		"apps":         {"id", "domain", "project_id", "environment_id"},
		"projects":     {"id", "team_id"},
		"environments": {"id", "project_id"},
		"teams":        {"id", ""},
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(c any) error {
		c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, column, schema string) int {
			if op == sqlite3.SQLITE_READ && schema == "main" {
				if permitted, ok := allowed[table]; ok && !slices.Contains(permitted, column) {
					return sqlite3.SQLITE_DENY
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if closeErr := conn.Close(); err != nil || closeErr != nil {
		t.Fatal("could not install fixture authorizer")
	}
	if err := s.db.QueryRowContext(ctx, "SELECT command FROM services LIMIT 1").Scan(new(string)); err == nil {
		t.Fatal("authorizer did not forbid private service cells")
	}

	blue := RecordedService{"api@blue", true, "active"}
	worker := RecordedService{"worker-v2.service", false, "failed"}
	batch := RecordedService{"Batch_1", true, "inactive"}
	green := RecordedService{"api@green", false, "active"}
	yes, no := true, false
	for _, test := range []struct {
		filter ServiceFilter
		want   []RecordedService
	}{
		{ServiceFilter{Domain: " APP.example.TEST "}, []RecordedService{blue, worker, batch, green}},
		{ServiceFilter{Domain: serviceApp, Status: "active"}, []RecordedService{blue, green}},
		{ServiceFilter{serviceApp, "failed", &no}, []RecordedService{worker}},
		{ServiceFilter{serviceApp, "inactive", &yes}, []RecordedService{batch}},
		{ServiceFilter{serviceApp, "", &yes}, []RecordedService{blue, batch}},
		{ServiceFilter{serviceApp, "", &no}, []RecordedService{worker, green}},
		{ServiceFilter{serviceApp, "failed", &yes}, []RecordedService{}},
		{ServiceFilter{Domain: "other.example.test"}, []RecordedService{{"other-app", true, "active"}}},
		{ServiceFilter{Domain: "static.example.test"}, []RecordedService{}},
	} {
		got, err := s.ListRecordedServices(ctx, test.filter)
		if err != nil || got == nil || !slices.Equal(got, test.want) {
			t.Fatalf("unexpected service projection: %v %v", got, err)
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), "PRIVATE") {
			t.Fatal("private metadata in output")
		}
	}
	encoded, err := json.Marshal(blue)
	if err != nil || string(encoded) != `{"name":"api@blue","enabled":true,"status":"active"}` {
		t.Fatal("unexpected service JSON shape")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	files, dirErr := os.ReadDir(filepath.Dir(path))
	if err != nil || dirErr != nil || stat.Mode().Perm() != 0400 || len(files) != 1 || fileDigest(t, path) != before {
		t.Fatal("snapshot modified")
	}
}

func TestRecordedServicesScope(t *testing.T) {
	ctx := context.Background()
	filter := ServiceFilter{Domain: serviceApp}
	s := openSnapshot(t, serviceFixture(t, `
		UPDATE services SET app_id=NULL,status='PRIVATE' WHERE app_id=3;
		UPDATE apps SET project_id=999 WHERE id=3;
		INSERT INTO services(app_id,name,status,unit_file,working_directory,command)
		VALUES (NULL,'app-example-test','PRIVATE','PRIVATE','PRIVATE','PRIVATE');`))
	if got, err := s.ListRecordedServices(ctx, filter); err != nil || len(got) != 4 {
		t.Fatal("unrelated unlinked or invalid records affected selected application", err)
	}
	for _, invalid := range []ServiceFilter{
		{}, {Domain: " "}, {Domain: "*"}, {Domain: "*.example.test"}, {Domain: "192.0.2.1"},
		{Domain: "https://app.example.test"}, {Domain: "app.example.test:80"},
		{Domain: "app.example.test\n"}, {Domain: serviceApp, Status: "running"},
		{Domain: serviceApp, Status: "ACTIVE"}, {Domain: serviceApp, Status: " scheduled"},
	} {
		if got, err := s.ListRecordedServices(ctx, invalid); err != ErrInvalidFilter || got != nil {
			t.Fatalf("invalid filter produced data or non-opaque error: %v", err)
		}
	}
	if got, err := s.ListRecordedServices(ctx, ServiceFilter{Domain: "missing.test"}); got != nil || err != ErrNotFound {
		t.Fatal("unknown domain was not distinguished from a valid empty inventory", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := s.ListRecordedServices(cancelled, filter); got != nil || err != context.Canceled {
		t.Fatal("query ignored cancellation", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListRecordedServices(ctx, filter); got != nil || err != ErrRead {
		t.Fatal("closed store produced a partial result", err)
	}
}

func TestRecordedServicesRejectBadOwnership(t *testing.T) {
	for _, q := range []string{
		"UPDATE apps SET project_id=NULL WHERE id=2",
		"UPDATE apps SET environment_id=NULL WHERE id=2",
		"UPDATE apps SET environment_id=2 WHERE id=2",
		"UPDATE apps SET project_id=2 WHERE id=2",
		"UPDATE environments SET project_id=2 WHERE id=1",
		"UPDATE projects SET team_id=999 WHERE id=1",
		"UPDATE projects SET team_id=NULL WHERE id=1",
		"DELETE FROM teams WHERE id=1",
		"DELETE FROM projects WHERE id=1",
		"DELETE FROM environments WHERE id=1",
		"UPDATE teams SET id=0 WHERE id=1; UPDATE projects SET team_id=0 WHERE id=1",
		"UPDATE apps SET domain='App.example.test' WHERE id=2",
		"INSERT INTO apps(id,domain) VALUES(4,'APP.example.test')",
		"INSERT INTO apps(id,domain) VALUES(4,' app.example.test ')",
		"DELETE FROM services; UPDATE apps SET project_id=NULL WHERE id=2",
	} {
		s := openSnapshot(t, serviceFixture(t, q))
		if got, err := s.ListRecordedServices(context.Background(), ServiceFilter{Domain: serviceApp}); got != nil || err != ErrRead {
			t.Errorf("%s: expected closed refusal, got %v", q, err)
		}
	}
}

func TestRecordedServicesRejectMalformedRows(t *testing.T) {
	// Row 1 is both last in creation order and filtered out. No already
	// validated prefix can be published, even with a narrower filter.
	for _, expr := range []string{
		"id=-1", "enabled=-1", "enabled=2", "enabled=0.5", "enabled='PRIVATE'",
		"status='running'", "status='ACTIVE'", "status='active'||char(0)", "status=x'616374697665'",
		"status=printf('%100000s','PRIVATE')", "name=''", "name='/PRIVATE'", "name='not ok'",
		"name='a'||char(0)||'PRIVATE'", "name='a'||char(10)", "name='COM1'", "name='nUl.service'",
		"name='api@blue.service'", "name='worker-v2'", "name='@blue'", "name='हैलो'", "name=printf('%065d',0)", "name=x'616263'",
		"created_at='2026-02-30T00:00:00'", "created_at=zeroblob(4096)", "created_at='PRIVATE'",
	} {
		s := openSnapshot(t, serviceFixture(t, "UPDATE services SET "+expr+" WHERE id=1"))
		yes := true
		if got, err := s.ListRecordedServices(context.Background(), ServiceFilter{serviceApp, "active", &yes}); got != nil || err != ErrRead {
			t.Errorf("%s: expected opaque refusal, got %v", expr, err)
		}
	}
}

func TestRecordedServicesRequireSchema(t *testing.T) {
	ctx := context.Background()
	f := ServiceFilter{Domain: serviceApp}
	s := openSnapshot(t, testSnapshot(t, nil))
	if got, err := s.ListRecordedServices(ctx, f); got != nil || err != ErrSchema {
		t.Fatal("incomplete service table treated as complete", err)
	}
	for _, q := range []string{
		"ALTER TABLE services DROP COLUMN created_at",
		"ALTER TABLE services DROP COLUMN status; ALTER TABLE services ADD COLUMN status TEXT GENERATED ALWAYS AS (command)",
		"ALTER TABLE services DROP COLUMN enabled; ALTER TABLE services ADD COLUMN enabled TEXT",
		"ALTER TABLE environments DROP COLUMN project_id; ALTER TABLE environments ADD COLUMN project_id INTEGER GENERATED ALWAYS AS (id)",
		"DROP TABLE teams; CREATE TABLE teams(id INTEGER,slug TEXT,PRIMARY KEY(id,slug))",
	} {
		s := openSnapshot(t, serviceFixture(t, q))
		if got, err := s.ListRecordedServices(ctx, f); got != nil || err != ErrSchema {
			t.Errorf("%s: unexpected result: %v", q, err)
		}
	}
}

func TestRecordedServicesRejectDuplicateName(t *testing.T) {
	s := openSnapshot(t, serviceFixture(t, `
		ALTER TABLE services RENAME TO original;
		CREATE TABLE services(id INTEGER PRIMARY KEY, app_id INTEGER, name TEXT, user TEXT,
			enabled INTEGER, status TEXT, created_at TEXT);
		INSERT INTO services SELECT id,app_id,name,user,enabled,status,created_at FROM original;
		UPDATE services SET name='api@blue' WHERE app_id=3;`))
	if got, err := s.ListRecordedServices(context.Background(), ServiceFilter{Domain: serviceApp}); got != nil || err != ErrRead {
		t.Fatal("accepted a service name with two owners", err)
	}
}

func TestRecordedServicesConflictingFilters(t *testing.T) {
	s := openSnapshot(t, serviceFixture(t, ""))
	for _, tt := range []struct {
		filter ServiceFilter
		want   string
	}{
		{ServiceFilter{Domain: serviceApp, Status: "failed"}, "worker-v2.service"},
		{ServiceFilter{Domain: serviceApp, Status: "inactive"}, "Batch_1"},
		{ServiceFilter{Domain: "other.example.test", Status: "active"}, "other-app"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			for range 10 {
				got, err := s.ListRecordedServices(context.Background(), tt.filter)
				if err != nil || len(got) != 1 || got[0].Name != tt.want {
					t.Fatal("owner or filters mixed across callers", err)
				}
				got[0].Name = "modified copy"
			}
		})
	}
}

func TestRecordedServicesBoundBeforeFiltering(t *testing.T) {
	for _, n := range []int{maxRecordedServices, maxRecordedServices + 1} {
		q := fmt.Sprintf(`
			DELETE FROM services WHERE app_id=2;
			WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<%d)
			INSERT INTO services(app_id,name,enabled,status,created_at,unit_file,working_directory,command)
			SELECT 2,printf('%%064d',i),1,'active','2026-01-01T00:00:00','PRIVATE','PRIVATE','PRIVATE' FROM seq;`, n)
		s := openSnapshot(t, serviceFixture(t, q))
		if n == maxRecordedServices {
			if got, err := s.ListRecordedServices(context.Background(), ServiceFilter{Domain: serviceApp}); err != nil || len(got) != n {
				t.Fatal("exact cap refused", err)
			}
		} else if got, err := s.ListRecordedServices(context.Background(), ServiceFilter{Domain: serviceApp, Status: "failed"}); got != nil || err != ErrRead {
			t.Fatal("filtered oversized inventory was not refused", err)
		}
	}
}
