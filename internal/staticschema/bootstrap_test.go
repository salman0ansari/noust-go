// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package staticschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/ownerschema"
)

func memory(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	exec(t, c, "PRAGMA temp_store=MEMORY")
	return c
}

func exec(t *testing.T, c *sql.Conn, query string) {
	t.Helper()
	if _, err := c.ExecContext(context.Background(), query); err != nil {
		t.Fatal(err)
	}
}

func rows(t *testing.T, c *sql.Conn, query string) [][]any {
	t.Helper()
	r, err := c.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	columns, err := r.Columns()
	if err != nil {
		t.Fatal(err)
	}
	result := [][]any{}
	for r.Next() {
		row := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := r.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func hash(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func checkBoundary(t *testing.T, c *sql.Conn, marker, tables int64) {
	t.Helper()
	for q, want := range map[string]int64{
		"PRAGMA main.application_id": marker,
		"PRAGMA main.user_version":   0,
		"PRAGMA foreign_keys":        1,
		"SELECT count(*) FROM main.sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*'": tables,
		"SELECT count(*) FROM schema_version":                                                     0,
		"SELECT count(*) FROM accounts":                                                           0,
		"SELECT count(*) FROM account_roles":                                                      0,
		"SELECT count(*) FROM roles":                                                              6,
		"SELECT count(*) FROM environments":                                                       1,
	} {
		if got := rows(t, c, q)[0][0]; got != want {
			t.Fatalf("%s: got %v, want %v", q, got, want)
		}
	}
	if len(rows(t, c, "PRAGMA main.foreign_key_check")) != 0 {
		t.Fatal("foreign key violation")
	}
}

// Measured on the complete Python fresh schema, not on a Go-created fixture.
func TestFreshPythonProjection(t *testing.T) {
	var ref struct {
		Source, CatalogueSHA256, ProbesSHA256 string
		Version, FullApplicationTables        int
		Objects                               []string
		Tables                                []struct {
			Name, SHA256                  string
			Columns, Indexes, ForeignKeys int
		}
		Codes   []int
		Results [][][]any
	}
	data, err := os.ReadFile("testdata/fresh.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		t.Fatal(err)
	}
	if ref.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || ref.Version != ownerschema.SourceVersion ||
		ref.FullApplicationTables != 183 || len(ref.Tables) != 5 || ref.CatalogueSHA256 != catalogueSHA256 {
		t.Fatal("wrong Python projection")
	}
	ctx := context.Background()
	c := memory(t)
	got, err := Bootstrap(ctx, c)
	if err != nil || got != (Result{Partial: true, SourceVersion: 18, TeamID: 1, ProjectID: 1, EnvironmentID: 1}) {
		t.Fatalf("unexpected bootstrap: %+v %v", got, err)
	}
	checkBoundary(t, c, ApplicationID, 16)
	var names []string
	for _, r := range rows(t, c, "SELECT name FROM main.sqlite_schema WHERE tbl_name IN ('apps','sites','deployments','releases','domains') ORDER BY rowid") {
		names = append(names, r[0].(string))
	}
	if !reflect.DeepEqual(names, ref.Objects) || !matchesCatalogue(ctx, c) {
		t.Fatalf("objects, order or definitions differ: %v", names)
	}
	var columns, indexes, foreign int
	for _, table := range ref.Tables {
		cols := rows(t, c, "PRAGMA table_xinfo("+table.Name+")")
		idx := rows(t, c, "PRAGMA index_list("+table.Name+")")
		details := [][][]any{}
		for _, r := range idx {
			details = append(details, rows(t, c, "PRAGMA index_xinfo("+r[1].(string)+")"))
		}
		fk := rows(t, c, "PRAGMA foreign_key_list("+table.Name+")")
		if len(cols) != table.Columns || len(idx) != table.Indexes || len(fk) != table.ForeignKeys ||
			hash(t, []any{cols, idx, details, fk}) != table.SHA256 {
			t.Errorf("metadata mismatch for %s", table.Name)
		}
		columns += len(cols)
		indexes += len(idx)
		foreign += len(fk)
		if rows(t, c, "SELECT count(*) FROM "+table.Name)[0][0] != int64(0) {
			t.Fatal("unexpected seed row")
		}
	}
	if columns != 93 || indexes != 12 || foreign != 7 {
		t.Fatal("incomplete projection")
	}

	probes, err := os.ReadFile("testdata/probes.sql")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(probes)
	if hex.EncodeToString(sum[:]) != ref.ProbesSHA256 || len(ref.Codes) != 57 || len(ref.Results) != 14 {
		t.Fatal("wrong trace")
	}
	exec(t, c, "BEGIN")
	var codes []int
	var snapshots [][][]any
	for i, q := range strings.Split(string(probes), "\n") {
		if q == "" || strings.HasPrefix(q, "--") {
			continue
		}
		code := 0
		if strings.HasPrefix(q, "SELECT ") {
			snapshots = append(snapshots, rows(t, c, q))
		} else if _, err := c.ExecContext(ctx, q); err != nil {
			var e sqlite3.Error
			if !errors.As(err, &e) || e.Code != sqlite3.ErrConstraint {
				t.Fatalf("line %d: %v", i+1, err)
			}
			code = int(e.ExtendedCode)
		}
		if len(codes) >= len(ref.Codes) || code != ref.Codes[len(codes)] {
			t.Fatalf("line %d: unexpected SQLite result %d", i+1, code)
		}
		codes = append(codes, code)
	}
	if len(codes) != len(ref.Codes) || len(snapshots) != len(ref.Results) {
		t.Fatal("truncated trace")
	}
	for i, snapshot := range snapshots {
		if hash(t, snapshot) != hash(t, ref.Results[i]) {
			t.Fatalf("effective defaults or row transitions differ at snapshot %d", i+1)
		}
	}
	if len(rows(t, c, "PRAGMA main.foreign_key_check")) != 0 {
		t.Fatal("inconsistent constraint trace")
	}
	exec(t, c, "ROLLBACK")
	checkBoundary(t, c, ApplicationID, 16)
}

func TestFreshOnly(t *testing.T) {
	ctx := context.Background()
	if got, err := Bootstrap(ctx, nil); got != (Result{}) || err != ownerschema.ErrConnection {
		t.Fatal("nil connection accepted")
	}
	for _, kind := range []string{"NOS1", "NSS1", "disabled FKs", "disabled checks", "caller transaction", "occupied", "pre-marked", "temp table", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			c := memory(t)
			want := ownerschema.ErrConnection
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			switch kind {
			case "NOS1":
				if _, err := ownerschema.Bootstrap(ctx, c); err != nil {
					t.Fatal(err)
				}
			case "NSS1":
				if _, err := Bootstrap(ctx, c); err != nil {
					t.Fatal(err)
				}
			case "disabled FKs":
				exec(t, c, "PRAGMA foreign_keys=OFF")
			case "disabled checks":
				exec(t, c, "PRAGMA ignore_check_constraints=ON")
			case "caller transaction":
				exec(t, c, "BEGIN IMMEDIATE")
			case "occupied":
				exec(t, c, "CREATE TABLE kept(x); INSERT INTO kept VALUES (23)")
			case "pre-marked":
				exec(t, c, "PRAGMA main.application_id=0x4e4f5331")
			case "temp table":
				exec(t, c, "CREATE TEMP TABLE extra(id INTEGER)")
			case "cancelled":
				cancel()
				want = context.Canceled
			}
			before := rows(t, c, "SELECT * FROM main.sqlite_schema ORDER BY rowid")
			id := rows(t, c, "PRAGMA main.application_id")[0][0]
			if got, err := Bootstrap(runCtx, c); got != (Result{}) || err != want {
				t.Fatalf("expected refusal, got %+v %v", got, err)
			}
			if !reflect.DeepEqual(before, rows(t, c, "SELECT * FROM main.sqlite_schema ORDER BY rowid")) || id != rows(t, c, "PRAGMA main.application_id")[0][0] {
				t.Fatal("input changed")
			}
			switch kind {
			case "NOS1":
				checkBoundary(t, c, ownerschema.ApplicationID, 11)
			case "NSS1":
				checkBoundary(t, c, ApplicationID, 16)
			case "caller transaction":
				exec(t, c, "ROLLBACK")
			case "occupied":
				if rows(t, c, "SELECT x FROM kept")[0][0] != int64(23) {
					t.Fatal("existing data changed")
				}
			}
		})
	}
}

func TestStaticGroupRollback(t *testing.T) {
	for _, point := range []string{"begin", "owner-marker", "table", "index", "column", "trigger", "ignored-trigger", "cancel", "marker", "ignored-marker", "FK-check", "commit"} {
		t.Run(point, func(t *testing.T) {
			c := memory(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ownerComplete, injected := false, false
			if err := c.Raw(func(dc any) error {
				dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, value, _ string) int {
					if !ownerComplete {
						ownerComplete = op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT"
						return sqlite3.SQLITE_OK
					}
					// Fail only in the static group, never in the owner transaction.
					match := point == "begin" && op == sqlite3.SQLITE_TRANSACTION && name == "BEGIN" ||
						point == "owner-marker" && op == sqlite3.SQLITE_PRAGMA && name == "application_id" && value == "" ||
						point == "table" && op == sqlite3.SQLITE_CREATE_TABLE && name == "releases" ||
						point == "index" && op == sqlite3.SQLITE_CREATE_INDEX && name == "idx_domains_one_primary" ||
						point == "column" && op == sqlite3.SQLITE_ALTER_TABLE && value == "domains" ||
						(point == "trigger" || point == "ignored-trigger" || point == "cancel") && op == sqlite3.SQLITE_CREATE_TRIGGER && name == "trg_sites_environment_update" ||
						(point == "marker" || point == "ignored-marker") && op == sqlite3.SQLITE_PRAGMA && name == "application_id" && value != "" ||
						point == "FK-check" && op == sqlite3.SQLITE_PRAGMA && name == "foreign_key_check" ||
						point == "commit" && op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT"
					if !match {
						return sqlite3.SQLITE_OK
					}
					injected = true
					if point == "cancel" {
						cancel()
					}
					if strings.HasPrefix(point, "ignored-") {
						return sqlite3.SQLITE_IGNORE
					}
					return sqlite3.SQLITE_DENY
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			got, err := Bootstrap(ctx, c)
			want := ErrBootstrap
			if point == "cancel" {
				want = context.Canceled
			}
			if !injected || got != (Result{}) || err != want {
				t.Fatalf("failure injected=%v: result=%+v err=%v", injected, got, err)
			}
			if err := c.Raw(func(dc any) error {
				dc.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			checkBoundary(t, c, ownerschema.ApplicationID, 11)
			if len(rows(t, c, "SELECT name FROM main.sqlite_schema WHERE tbl_name IN ('apps','sites','deployments','releases','domains')")) != 0 {
				t.Fatal("static objects survived rollback")
			}
			exec(t, c, "BEGIN IMMEDIATE; ROLLBACK")
			if got, err := Bootstrap(context.Background(), c); got != (Result{}) || err != ownerschema.ErrConnection {
				t.Fatal("adopted residual owner stage")
			}
		})
	}
}
