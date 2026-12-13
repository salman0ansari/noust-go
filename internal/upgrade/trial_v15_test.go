// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package upgrade

import (
	"bytes"
	"context"
	"database/sql"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func trialCopy(t *testing.T, use func(*sql.Conn)) {
	t.Helper()
	ctx := context.Background()
	data, err := trialSourceImage(ctx)
	if err != nil || !standalone(data) {
		t.Fatal("source fixture unavailable")
	}
	before := bytes.Clone(data)
	defer clear(data)
	defer clear(before)
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, data); err != nil {
			return err
		}
		use(db)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, data) {
		t.Fatal("source bytes changed")
	}
}

func TestTrialV15Oracle(t *testing.T) {
	ctx := context.Background()
	for _, split := range []bool{false, true} {
		want := V15Report{From: 15, To: 16, SplitRoles: split, ApplicationTables: 157, TablesAdded: 15, IndexesAdded: 5, RoleDefinitions: 6, InMemoryOnly: true,
			SourceFingerprint:      "ed5e11897e907341b44b7b87d7421c7b7acbfda21f68ea52b28646725cf3f944",
			DestinationFingerprint: "bcd9e4e5dcd207496d0d733b2f63e925458790e20deb0e2a1a66564d09f384db"}
		if split {
			want.EditedDefinitions = 1
		}
		if got, err := RehearseV15(ctx, split); err != nil || got != want {
			t.Fatalf("public projection %+v %v", got, err)
		}
		trialCopy(t, func(db *sql.Conn) {
			const fk = "SELECT count(*) FROM main.sqlite_schema s,pragma_foreign_key_list(s.name) WHERE s.type='table'"
			if !trialStage(ctx, db, 15) || count(t, db, fk) != 83 {
				t.Fatal("wrong source projection")
			}
			if got, err := trialStep(ctx, db, split); err != nil || got != want {
				t.Fatalf("step %+v %v", got, err)
			}
			if count(t, db, fk) != 85 || count(t, db, "SELECT count(*) FROM sqlite_schema") != 343 ||
				count(t, db, "SELECT count(*) FROM sqlite_schema WHERE type='index' AND sql IS NOT NULL") != 56 ||
				count(t, db, `SELECT count(*) FROM pragma_foreign_key_list('account_roles')
					WHERE "table"='accounts' AND "from"='account_id' AND "to"='id' AND on_delete='CASCADE'`) != 1 {
				t.Fatal("wrong destination projection")
			}
			var edited, permissions, base int
			if err := db.QueryRowContext(ctx, "SELECT edited,json_array_length(permissions),json_array_length(base) FROM roles WHERE name='admin'").Scan(&edited, &permissions, &base); err != nil {
				t.Fatal(err)
			}
			if !split && (edited != 0 || permissions != 34 || base != 0) || split && (edited != 1 || permissions != 29 || base != 34) {
				t.Fatal("wrong split projection")
			}
			// The ordinary ladder still starts at 16. It is not the proof
			// of the role transition and must not accept v15 input.
			if next, err := rehearse(ctx, db); err != nil || next.From != 16 || next.To != 18 || len(next.Steps) != 2 {
				t.Fatal("did not converge with the standard ladder")
			}
		})
	}
	input, err := trialSourceImage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(input)
	refuse(t, ctx, input, ErrSchema)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := RehearseV15(cancelled, true); got != (V15Report{}) || err != context.Canceled {
		t.Fatal("accepted cancellation")
	}
}

func TestTrialV15StrictScope(t *testing.T) {
	for name, change := range map[string]string{
		"ledger gap":                   "DELETE FROM schema_version WHERE version=14",
		"mislabelled":                  "INSERT INTO schema_version(version) VALUES (16)",
		"partial":                      "DROP TRIGGER trg_sites_environment_insert",
		"wrong hierarchy":              "UPDATE teams SET name='Other'",
		"unassigned custom definition": `INSERT INTO custom_roles(name,label,permissions,created_at,updated_at) VALUES('empty','Empty','[]',1,1)`,
		"other data":                   `INSERT INTO apps(domain,app_path) VALUES('placeholder.example.test','')`,
		"checks off":                   "PRAGMA foreign_keys=OFF",
	} {
		t.Run(name, func(t *testing.T) {
			trialCopy(t, func(db *sql.Conn) {
				exec(t, db, change)
				if r, err := trialStep(context.Background(), db, false); err != ErrSchema || r != (V15Report{}) {
					t.Fatal("unexpected acceptance")
				}
				if count(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='roles'") != 0 {
					t.Fatal("changed unsupported input")
				}
			})
		})
	}
}

func TestTrialV15Rollback(t *testing.T) {
	for _, point := range []string{"index", "seed", "split", "stamp", "cancel", "commit", "ignored commit"} {
		t.Run(point, func(t *testing.T) {
			trialCopy(t, func(db *sql.Conn) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				injected, stamped := false, false
				if err := db.Raw(func(raw any) error {
					raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, _, _ string) int {
						if op == sqlite3.SQLITE_INSERT && name == "schema_version" {
							stamped = true
						}
						match := point == "index" && op == sqlite3.SQLITE_CREATE_INDEX && name == "idx_source_forwards_state" ||
							point == "seed" && op == sqlite3.SQLITE_INSERT && name == "roles" ||
							point == "split" && op == sqlite3.SQLITE_UPDATE && name == "roles" ||
							point == "stamp" && op == sqlite3.SQLITE_INSERT && name == "schema_version" ||
							point == "cancel" && stamped && op == sqlite3.SQLITE_READ ||
							(point == "commit" || point == "ignored commit") && stamped && op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT"
						if !match {
							return sqlite3.SQLITE_OK
						}
						injected = true
						if point == "ignored commit" {
							return sqlite3.SQLITE_IGNORE
						}
						if point == "cancel" {
							cancel()
							return sqlite3.SQLITE_OK
						}
						return sqlite3.SQLITE_DENY
					})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				got, err := trialStep(ctx, db, true)
				if !injected || err == nil || got != (V15Report{}) {
					t.Fatalf("injection=%v err=%v", injected, err)
				}
				if err := db.Raw(func(raw any) error { raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil); return nil }); err != nil {
					t.Fatal(err)
				}
				if !trialStage(context.Background(), db, 15) || !trialTransaction(db, false) {
					t.Fatal("partial DDL, catalog or ledger survived rollback")
				}
				if r, e := trialStep(context.Background(), db, true); e != nil || r.To != 16 {
					t.Fatal("retry refused")
				}
			})
		})
	}
}
