// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package freshschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

var expected = Report{
	ProductVersion: "4.3.0", SchemaVersion: 18,
	ApplicationTables: 183, SQLiteTables: 1, ApplicationColumns: 1797,
	Indexes: 213, AutoIndexes: 141, Triggers: 8, ForeignKeys: 87, RoleDefinitions: 6,
	Fingerprint:  "08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3",
	InMemoryOnly: true,
}

func TestCheck(t *testing.T) {
	if got, err := Check(nil); err != ErrCheck || got != (Report{}) {
		t.Fatal("nil context accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := Check(ctx); err != context.Canceled || got != (Report{}) {
		t.Fatal("cancelled context accepted")
	}
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := Check(context.Background())
			if err != nil || got != expected {
				t.Fatalf("unexpected check result: %+v %v", got, err)
			}
			wire, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			const allowed = `{"product_version":"4.3.0","schema_version":18,"application_tables":183,"sqlite_tables":1,"application_columns":1797,"indexes":213,"auto_indexes":141,"triggers":8,"foreign_keys":87,"role_definitions":6,"accounts":0,"grants":0,"fingerprint":"08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3","in_memory_only":true,"installed":false}`
			if string(wire) != allowed {
				t.Fatal("report shape or content changed")
			}
		})
	}
}

func memory(t *testing.T) *sql.Conn {
	t.Helper()
	pool, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	c, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	exec(t, c, "PRAGMA temp_store=MEMORY")
	return c
}

func exec(t *testing.T, c *sql.Conn, q string) {
	t.Helper()
	if _, err := c.ExecContext(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}

func rows(t *testing.T, c *sql.Conn, q string) [][]any {
	t.Helper()
	data, err := readRows(context.Background(), c, q)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func hash(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func ident(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// Independent reference measured after Python's complete _create_fresh_schema
// with a fixed synthetic seed clock. No account, password or token fixtures.
func TestPinnedPython(t *testing.T) {
	var ref struct {
		Source        string
		DDL           int
		FixtureSHA256 string `json:"fixture_sha256"`
		Fingerprint   string
		SeedSHA256    string `json:"seed_sha256"`
		Seeds         [][][]any
		Metadata      map[string]string
	}
	raw, err := os.ReadFile("testdata/fresh.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(fixture))
	if ref.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || ref.DDL != 328 ||
		ref.FixtureSHA256 != hex.EncodeToString(sum[:]) || ref.Fingerprint != structureSHA256 ||
		ref.SeedSHA256 != seedSHA256 || len(ref.Metadata) != 184 || len(ref.Seeds) != len(seedQueries) {
		t.Fatal("wrong or incomplete oracle")
	}
	c := memory(t)
	ctx := context.Background()
	r, err := check(ctx, c)
	if err != nil || r != expected {
		t.Fatalf("check mismatch %+v %v", r, err)
	}
	if rows(t, c, "PRAGMA main.schema_version")[0][0] != int64(ref.DDL) ||
		rows(t, c, "PRAGMA main.application_id")[0][0] != int64(0) || rows(t, c, "PRAGMA main.user_version")[0][0] != int64(0) ||
		rows(t, c, "PRAGMA main.integrity_check")[0][0] != "ok" || len(rows(t, c, "PRAGMA main.foreign_key_check")) != 0 ||
		len(rows(t, c, "SELECT name FROM sqlite_schema")) != 405 || fingerprint(ctx, c) != ref.Fingerprint {
		t.Fatal("catalogue or integrity mismatch")
	}

	counts := map[string]int64{"schema_version": 1, "teams": 1, "projects": 1, "environments": 1, "roles": 6, "sqlite_sequence": 3}
	for name, digest := range ref.Metadata {
		table := ident(name)
		cols := rows(t, c, "PRAGMA table_xinfo("+table+")")
		idx := rows(t, c, "PRAGMA index_list("+table+")")
		details := [][][]any{}
		for _, index := range idx {
			details = append(details, rows(t, c, "PRAGMA index_xinfo("+ident(index[1].(string))+")"))
		}
		fks := rows(t, c, "PRAGMA foreign_key_list("+table+")")
		if hash(t, []any{cols, idx, details, fks}) != digest {
			t.Errorf("defaults, keys or index metadata differ: %s", name)
		}
		if rows(t, c, "SELECT count(*) FROM "+table)[0][0] != counts[name] {
			t.Errorf("unexpected row count in %s", name)
		}
	}
	for i, q := range seedQueries {
		if hash(t, rows(t, c, q)) != hash(t, ref.Seeds[i]) {
			t.Fatalf("seed projection %d differs", i)
		}
	}
	// The per-row comparisons above include every permission in order, the
	// protected owner definition and the default project/environment IDs.
	if hash(t, ref.Seeds) != seedSHA256 || len(ref.Seeds[4]) != 6 {
		t.Fatal("seed reference inconsistent")
	}
	owners := rows(t, c, "SELECT t.slug,p.slug,e.slug FROM teams t JOIN projects p ON p.team_id=t.id JOIN environments e ON e.project_id=p.id")
	if !reflect.DeepEqual(owners, [][]any{{"default", "default", "production"}}) {
		t.Fatal("wrong hierarchy")
	}
	for i, role := range []string{"viewer", "operator", "admin", "security", "auditor", "owner"} {
		if ref.Seeds[4][i][0] != role {
			t.Fatal("role catalogue changed")
		}
	}
	if got, err := check(ctx, c); got != (Report{}) || err != ErrCheck {
		t.Fatal("reused initialized connection")
	}
}

func TestRejectNonFresh(t *testing.T) {
	for name, setup := range map[string]string{
		"active transaction":    "BEGIN IMMEDIATE",
		"prior table":           "CREATE TABLE marker(x); INSERT INTO marker VALUES (23)",
		"history":               "CREATE TABLE marker(x); DROP TABLE marker",
		"previous version":      "PRAGMA user_version=18",
		"old marker":            "PRAGMA application_id=0x4e535331",
		"foreign keys disabled": "PRAGMA foreign_keys=OFF",
		"checks disabled":       "PRAGMA ignore_check_constraints=ON",
		"no journal":            "PRAGMA journal_mode=OFF",
		"temp policy":           "PRAGMA temp_store=DEFAULT",
		"other schema":          "CREATE TEMP TABLE other(id)",
	} {
		t.Run(name, func(t *testing.T) {
			c := memory(t)
			exec(t, c, setup)
			before := rows(t, c, "SELECT * FROM main.sqlite_schema ORDER BY rowid")
			if r, err := check(context.Background(), c); r != (Report{}) || err != ErrCheck {
				t.Fatal("ineligible connection used")
			}
			if !reflect.DeepEqual(before, rows(t, c, "SELECT * FROM main.sqlite_schema ORDER BY rowid")) {
				t.Fatal("changed a pre-existing schema")
			}
			if name == "active transaction" {
				exec(t, c, "ROLLBACK")
			}
			if name == "prior table" && rows(t, c, "SELECT x FROM marker")[0][0] != int64(23) {
				t.Fatal("existing row changed")
			}
		})
	}
}

func TestAtomicRollback(t *testing.T) {
	for _, point := range []string{"begin", "ignored begin", "table", "index", "column", "project", "trigger", "ignored trigger", "roles", "late table", "version", "ignored version", "integrity", "cancel early", "cancel late", "commit", "ignored commit"} {
		t.Run(point, func(t *testing.T) {
			c := memory(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injected, versionAttempted := false, false
			if err := c.Raw(func(dc any) error {
				dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, value, _ string) int {
					// SQLite may run quick_check internally while adding a
					// column. Target the final check only after the stamp.
					if op == sqlite3.SQLITE_INSERT && name == "schema_version" {
						versionAttempted = true
					}
					match := false
					switch point {
					case "begin", "ignored begin":
						match = op == sqlite3.SQLITE_TRANSACTION && name == "BEGIN"
					case "table":
						match = op == sqlite3.SQLITE_CREATE_TABLE && name == "apps"
					case "index":
						match = op == sqlite3.SQLITE_CREATE_INDEX && name == "idx_domains_one_primary"
					case "column":
						match = op == sqlite3.SQLITE_ALTER_TABLE && value == "domains"
					case "project", "cancel early":
						match = op == sqlite3.SQLITE_INSERT && name == "projects"
					case "trigger", "ignored trigger":
						match = op == sqlite3.SQLITE_CREATE_TRIGGER && name == "trg_backup_schedules_environment_update"
					case "roles":
						match = op == sqlite3.SQLITE_INSERT && name == "roles"
					case "late table":
						match = op == sqlite3.SQLITE_CREATE_TABLE && name == "compose_gate_state"
					case "version", "ignored version":
						match = op == sqlite3.SQLITE_INSERT && name == "schema_version"
					case "integrity", "cancel late":
						match = versionAttempted && op == sqlite3.SQLITE_PRAGMA && name == "quick_check"
					case "commit", "ignored commit":
						match = op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT"
					}
					if !match {
						return sqlite3.SQLITE_OK
					}
					injected = true
					if strings.HasPrefix(point, "cancel ") {
						cancel()
						return sqlite3.SQLITE_OK
					}
					if strings.HasPrefix(point, "ignored ") {
						return sqlite3.SQLITE_IGNORE
					}
					return sqlite3.SQLITE_DENY
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			got, err := check(ctx, c)
			if !injected || got != (Report{}) || err != ErrCheck {
				t.Fatalf("injected=%v result=%+v err=%v", injected, got, err)
			}
			if strings.HasPrefix(point, "cancel ") && ctx.Err() != context.Canceled {
				t.Fatal("missed cancellation")
			}
			if err := c.Raw(func(dc any) error { dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil); return nil }); err != nil {
				t.Fatal(err)
			}
			if !autoCommit(c, true) || len(rows(t, c, "SELECT name FROM main.sqlite_schema")) != 0 ||
				rows(t, c, "PRAGMA main.schema_version")[0][0] != int64(0) ||
				rows(t, c, "PRAGMA main.user_version")[0][0] != int64(0) ||
				rows(t, c, "PRAGMA main.application_id")[0][0] != int64(0) {
				t.Fatal("transaction or schema survived a failed bootstrap")
			}
		})
	}
}
