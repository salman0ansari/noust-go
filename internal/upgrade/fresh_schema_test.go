// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build cgo

package upgrade

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"testing"

	"github.com/mattn/go-sqlite3"
)

// Build each catalogue independently, without exposing freshschema's
// private connection or adding a way to save its database. This test
// compares definitions, not the order of creation or user rows.
func TestFreshSchemaConverges(t *testing.T) {
	ctx := context.Background()
	ddl, err := os.ReadFile("../freshschema/fixture.sql")
	if err != nil {
		t.Fatal(err)
	}

	type object [4]string
	catalogue := func(db *sql.Conn) []object {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY type,name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []object
		for rows.Next() {
			var obj object
			if err := rows.Scan(&obj[0], &obj[1], &obj[2], &obj[3]); err != nil {
				t.Fatal(err)
			}
			out = append(out, obj)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	var fresh, upgraded []object
	var data []byte
	if err := memory(ctx, func(db *sql.Conn) error {
		exec(t, db, "BEGIN IMMEDIATE")
		exec(t, db, string(ddl))
		exec(t, db, "INSERT INTO schema_version(version) VALUES (18); COMMIT")
		fresh = catalogue(db)
		return db.Raw(func(raw any) error {
			var err error
			data, err = raw.(*sqlite3.SQLiteConn).Serialize("main")
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	defer clear(data)

	if err := memory(ctx, func(db *sql.Conn) error {
		exec(t, db, fixture)
		prepared(t, db)
		upgraded = catalogue(db)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(fresh) != 405 || len(upgraded) != 405 {
		t.Fatalf("catalogue sizes fresh=%d upgraded=%d", len(fresh), len(upgraded))
	}
	if !slices.Equal(fresh, upgraded) {
		for i, obj := range fresh {
			if obj != upgraded[i] {
				t.Errorf("fresh %s %s differs from upgraded %s %s", obj[0], obj[1], upgraded[i][0], upgraded[i][1])
			}
		}
	}
	r := mustRehearse(t, data)
	if !r.Rehearsal || r.From != 18 || r.To != 18 || len(r.Steps) != 0 {
		t.Fatal("canonical fresh v18 image should require no structural changes")
	}
}
