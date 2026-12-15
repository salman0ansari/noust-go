// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func TestFailedUniqueIndexDoesNotAdvanceOrLeak(t *testing.T) {
	ctx := context.Background()
	data := image(t, func(db *sql.Conn) {
		// A pre-release table without its unique index and two conflicting
		// rows. Do not delete a duplicate or silently pretend it migrated.
		for _, o := range ladder[1].objects {
			if o.name == "cron_once_history" {
				exec(t, db, o.ddl)
			}
		}
		exec(t, db, `INSERT INTO cron_once_history(name,command,run_at,result,retired_at) VALUES
        ('PRIVATE','PRIVATE-1','same','success','a'),('PRIVATE','PRIVATE-2','same','success','b')`)
	})
	refuse(t, ctx, data, ErrMigration)
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, data); err != nil {
			return err
		}
		if report, err := rehearse(ctx, db); err == nil || !reflect.DeepEqual(report, Report{}) {
			t.Fatal("failed to refuse conflict")
		}
		verifyRollback(t, db)
		if count(t, db, "SELECT COUNT(*) FROM cron_once_history") != 2 {
			t.Fatal("conflicting source rows were changed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func verifyRollback(t *testing.T, db *sql.Conn) {
	t.Helper()
	if count(t, db, "SELECT MAX(version) FROM schema_version") != 17 ||
		count(t, db, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('installed_software','account_dashboards')") != 2 ||
		count(t, db, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('first_deploys','idx_first_deploys_domain','compose_gate_state')") != 0 ||
		count(t, db, "SELECT COUNT(*) FROM pragma_table_xinfo('approval_requests') WHERE name='client'") != 0 {
		t.Fatal("lost v17 or retained a partial v18")
	}
}

func TestInterruptedCommitRollsBackStampAndRetries(t *testing.T) {
	ctx := context.Background()
	data := image(t, nil)
	before := bytes.Clone(data)
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, data); err != nil {
			return err
		}
		if _, err := apply(ctx, db, ladder[0]); err != nil {
			return err
		}
		// Deny COMMIT only after SQLite prepared the v18 ledger INSERT.
		// This fault runs solely on the disposable, private connection.
		stamped, denied := false, false
		if err := db.Raw(func(raw any) error {
			raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, schema string) int {
				if op == sqlite3.SQLITE_INSERT && schema == "main" && a == "schema_version" {
					stamped = true
				}
				if op == sqlite3.SQLITE_TRANSACTION && a == "COMMIT" && stamped {
					denied = true
					return sqlite3.SQLITE_DENY
				}
				return sqlite3.SQLITE_OK
			})
			return nil
		}); err != nil {
			return err
		}
		if _, err := apply(ctx, db, ladder[1]); err == nil || !stamped || !denied {
			t.Fatal("commit interruption not reached")
		}
		if err := db.Raw(func(raw any) error {
			raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil)
			return nil
		}); err != nil {
			return err
		}
		verifyRollback(t, db)
		got, err := rehearse(ctx, db)
		if err != nil || got.From != 17 || got.To != 18 || len(got.Steps) != 1 || !got.Steps[0].Advance {
			t.Fatalf("retry did not resume from v17: %+v %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, data) {
		t.Fatal("input changed")
	}
}

func TestPrivateMemoryAndCanceledImport(t *testing.T) {
	data := image(t, nil)
	ctx := context.Background()
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, data); err != nil {
			return err
		}
		if count(t, db, "SELECT COUNT(*) FROM pragma_database_list WHERE file!='' OR name NOT IN ('main','temp')") != 0 ||
			count(t, db, "PRAGMA temp_store") != 2 || count(t, db, "PRAGMA trusted_schema") != 0 ||
			count(t, db, "PRAGMA foreign_keys") != 1 {
			t.Fatal("unsafe rehearsal connection")
		}
		interrupted, cancel := context.WithCancel(ctx)
		cancel()
		if err := load(interrupted, db, data); err == nil {
			t.Fatal("accepted canceled copy")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotPageSizes(t *testing.T) {
	for _, q := range []string{"PRAGMA page_size=512", "PRAGMA page_size=8192", "PRAGMA page_size=65536"} {
		t.Run(q, func(t *testing.T) {
			var data []byte
			if err := memory(context.Background(), func(db *sql.Conn) error {
				exec(t, db, q)
				exec(t, db, fixture)
				return db.Raw(func(raw any) error {
					var err error
					data, err = raw.(*sqlite3.SQLiteConn).Serialize("main")
					return err
				})
			}); err != nil {
				t.Fatal(err)
			}
			mustRehearse(t, data)
		})
	}
}

// These hashes are independently computed by running the upstream Python
// apply_v17/apply_v18 on the canonical fixture. Test the entire catalogue,
// not just object counts, even when no Python interpreter is installed.
func TestPythonCatalogue(t *testing.T) {
	want := [...]string{
		"c31f7e8f3abd5bcf94c25b14fea172a9a3c3edb09473c68070f1794be9303327",
		"f870e13b34bb19be8fc1b25767782ed95ba01bde0e40bea2930e9dca04bf1a7a",
	}
	ctx := context.Background()
	if err := memory(ctx, func(db *sql.Conn) error {
		exec(t, db, fixture)
		for i, r := range ladder {
			if _, err := apply(ctx, db, r); err != nil {
				return err
			}
			h := sha256.New()
			rows, err := db.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type,name`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var kind, name, table, ddl string
				if err := rows.Scan(&kind, &name, &table, &ddl); err != nil {
					rows.Close()
					return err
				}
				for _, v := range []string{kind, name, table, ddl} {
					h.Write([]byte(v))
					h.Write([]byte{0})
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != want[i] {
				t.Fatalf("v%d diverged from Python catalogue", r.version)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
