// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func drillFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func drillFixture(t *testing.T, sqlText string) (*Store, string) {
	t.Helper()
	path := testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(sqlText); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	return openSnapshot(t, path), path
}

// Check the actual SQL read set in addition to inspecting the JSON. It
// must be possible to serve this projection without reading private cells.
func onlyDrillColumns(t *testing.T, s *Store) {
	t.Helper()
	allowed := map[string][]string{
		"pragma_table_xinfo": {"name", "type", "hidden", "pk"},
		"pragma_table_list":  {"name", "type", "schema"},
		"restore_drills":     {"id", "app_domain", "trigger", "ok", "started_at", "finished_at"},
		"apps":               {"id", "domain", "project_id", "environment_id"},
		"projects":           {"id", "team_id"}, "teams": {"id", ""},
		"environments": {"id", "project_id"},
	}
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(c any) error {
		c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, column, schema string) int {
			if op == sqlite3.SQLITE_READ && schema == "main" && table != "sqlite_master" &&
				!slices.Contains(allowed[table], column) {
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"SELECT backup_id FROM restore_drills", "SELECT report FROM restore_drills", "SELECT app_path FROM apps"} {
		if stmt, err := conn.PrepareContext(context.Background(), query); err == nil {
			stmt.Close()
			t.Fatal("authorizer did not prohibit private field")
		}
	}
}

func TestRecordedDrillsReference(t *testing.T) {
	var reference struct {
		Source string `json:"source"`
		Cases  []struct {
			Limit   int            `json:"limit"`
			History map[string]any `json:"history"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(drillFile(t, "testdata/drills.json"), &reference); err != nil ||
		reference.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(reference.Cases) != 4 {
		t.Fatal("unexpected oracle")
	}
	// Use a complete fresh v18 schema, including the domain primary. Like
	// the Python fixture, delete/recreate the app after recording drills.
	path := filepath.Join(t.TempDir(), "fixture.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	const register = `
	INSERT INTO apps(domain,app_type,app_path,project_id,environment_id)
	VALUES('app.example.test','static','',1,1);
	INSERT INTO domains(app_id,domain,kind) VALUES(last_insert_rowid(),'app.example.test','primary');`
	_, err = db.Exec("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY;" +
		string(drillFile(t, "../freshschema/fixture.sql")) + "INSERT INTO schema_version(version) VALUES(18);" +
		register + string(drillFile(t, "testdata/drills.sql")) +
		"DELETE FROM apps WHERE domain='app.example.test';" + register)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatalf("setup: %v, %v", err, closeErr)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, path)
	s := openSnapshot(t, path)
	onlyDrillColumns(t, s)
	for _, tc := range reference.Cases {
		domain := tc.History["domain"].(string)
		got, err := s.ListRecordedDrills(context.Background(), strings.ToUpper(domain), tc.Limit)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got)
		var fields map[string]any
		if err != nil || json.Unmarshal(raw, &fields) != nil || !reflect.DeepEqual(fields, tc.History) {
			t.Fatal("recorded domain projection differs from pinned Python fixture")
		}
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0400 || fileDigest(t, path) != before {
		t.Fatal("source modified")
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Fatal("unexpected sidecars")
	}
}

func TestRecordedDrillsSelectors(t *testing.T) {
	s, _ := drillFixture(t, string(drillFile(t, "testdata/drills.sql"))+
		"UPDATE restore_drills SET ok=3 WHERE id=3;")
	ctx := context.Background()
	for _, tc := range []struct {
		raw   string
		limit int
		want  error
	}{
		{"", 10, ErrInvalidFilter}, {"127.0.0.1", 10, ErrInvalidFilter}, {"https://app.example.test", 10, ErrInvalidFilter},
		{"app.example.test", 0, ErrInvalidFilter}, {"app.example.test", -1, ErrInvalidFilter},
		{"app.example.test", 101, ErrInvalidFilter}, {"missing.example.test", 10, ErrNotFound},
		{"static.example.test", 10, ErrRead}, {"other.example.test", 10, ErrRead},
	} {
		if got, err := s.ListRecordedDrills(ctx, tc.raw, tc.limit); err != tc.want || !reflect.DeepEqual(got, DrillHistory{}) {
			t.Fatal("invalid selection yielded results or wrong error")
		}
	}
	got, err := s.ListRecordedDrills(ctx, " APP.example.TEST ", DefaultDrillLimit)
	if err != nil || len(got.Items) != 4 || got.Domain != "app.example.test" {
		t.Fatal("unrelated malformed domain affected the selection")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ListRecordedDrills(canceled, "app.example.test", 1); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled read succeeded")
	}
}

func TestRecordedDrillsInvalidRecords(t *testing.T) {
	// Permit SQL NULLs in this malformed copy. Every bad value in row #1
	// must refuse even a one-row request that would otherwise just show #5.
	seed := strings.ReplaceAll(string(drillFile(t, "testdata/drills.sql")), "NOT NULL", "")
	for _, tc := range []struct {
		name, change string
		want         error
	}{
		{"missing", "DROP TABLE restore_drills", ErrSchema},
		{"view", "ALTER TABLE restore_drills RENAME TO old; CREATE VIEW restore_drills AS SELECT * FROM old", ErrSchema},
		{"missing ok", "ALTER TABLE restore_drills DROP COLUMN ok", ErrSchema},
		{"computed", "ALTER TABLE restore_drills DROP COLUMN ok; ALTER TABLE restore_drills ADD COLUMN ok INTEGER GENERATED ALWAYS AS (1)", ErrSchema},
		{"bad key", "ALTER TABLE restore_drills RENAME TO old; CREATE TABLE restore_drills AS SELECT * FROM old", ErrSchema},
		{"missing team", "DELETE FROM teams", ErrRead},
		{"missing project", "DELETE FROM projects", ErrRead},
		{"null environment", "UPDATE apps SET environment_id=NULL WHERE id=2", ErrRead},
		{"duplicate domain", "UPDATE apps SET domain='APP.example.test' WHERE id=1", ErrRead},
		{"crossed owner", "INSERT INTO teams(id) VALUES(2); INSERT INTO projects(id,team_id) VALUES(2,2); UPDATE environments SET project_id=2", ErrRead},
		{"negative id", "UPDATE restore_drills SET id=-1 WHERE id=1", ErrRead},
		{"imprecise id", "UPDATE restore_drills SET id=9007199254740992 WHERE id=1", ErrRead},
		{"null ok", "UPDATE restore_drills SET ok=NULL WHERE id=1", ErrRead},
		{"float ok", "UPDATE restore_drills SET ok=0.5 WHERE id=1", ErrRead},
		{"out of range", "UPDATE restore_drills SET ok=-1 WHERE id=1", ErrRead},
		{"unknown trigger", "UPDATE restore_drills SET trigger='private' WHERE id=1", ErrRead},
		{"blob trigger", "UPDATE restore_drills SET trigger=CAST('manual' AS blob) WHERE id=1", ErrRead},
		{"null trigger", "UPDATE restore_drills SET trigger=NULL WHERE id=1", ErrRead},
		{"null start", "UPDATE restore_drills SET started_at=NULL WHERE id=1", ErrRead},
		{"naive", "UPDATE restore_drills SET started_at='2026-01-01T03:00:00' WHERE id=1", ErrRead},
		{"no finish", "UPDATE restore_drills SET finished_at=NULL WHERE id=1", ErrRead},
		{"not utc", "UPDATE restore_drills SET finished_at='2026-01-03T00:00:00+05:30' WHERE id=1", ErrRead},
		{"impossible", "UPDATE restore_drills SET finished_at='2026-02-29T00:00:00+00:00' WHERE id=1", ErrRead},
		{"oversize", "UPDATE restore_drills SET started_at=printf('%09999d',1) WHERE id=1", ErrRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := drillFixture(t, seed+tc.change)
			got, err := s.ListRecordedDrills(context.Background(), "app.example.test", 1)
			if err != tc.want || !reflect.DeepEqual(got, DrillHistory{}) {
				t.Fatal("bad record yielded results or wrong error", err)
			}
		})
	}
}

func TestRecordedDrillsBounds(t *testing.T) {
	const extra = `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<%d)
		INSERT INTO restore_drills(app_domain,trigger,ok,started_at,finished_at,report)
		SELECT 'app.example.test','manual',0,'2026-01-05T00:00:00+00:00','2026-01-05T00:00:01+00:00',''
		FROM seq;`
	for _, n := range []int{maxDomainDrills, maxDomainDrills + 1} {
		s, _ := drillFixture(t, string(drillFile(t, "testdata/drills.sql"))+fmt.Sprintf(extra, n-4))
		got, err := s.ListRecordedDrills(context.Background(), "app.example.test", MaxDrillLimit)
		if n == maxDomainDrills {
			if err != nil || len(got.Items) != 100 || got.LastOKID == nil || *got.LastOKID != 4 {
				t.Fatal("boundary or success outside page lost")
			}
		} else if err != ErrRead || !reflect.DeepEqual(got, DrillHistory{}) {
			t.Fatal("oversize history silently truncated")
		}
	}
}
