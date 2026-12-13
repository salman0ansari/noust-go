// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build cgo

package upgrade

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Compare the entire canonical catalogue, including SQLite's own sequence
// table and automatic indexes. Fresh installs and upgrades may create the
// same objects in different orders, so compare by object type and name.
type trialObject [4]string

func trialObjects(t *testing.T, c *sql.Conn) []trialObject {
	t.Helper()
	rows, err := c.QueryContext(context.Background(),
		"SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY type,name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var objects []trialObject
	for rows.Next() {
		var obj trialObject
		if err := rows.Scan(&obj[0], &obj[1], &obj[2], &obj[3]); err != nil {
			t.Fatal(err)
		}
		objects = append(objects, obj)
	}
	if err := rows.Err(); err != nil || len(objects) != 405 {
		t.Fatalf("catalogue rows=%d err=%v", len(objects), err)
	}
	return objects
}

// The split fixture differs only in three admin columns. Identity, label,
// description, provenance, times and every other role remain byte-identical.
type trialRole struct {
	fixed, permissions, base string
	edited                   int
}

func trialRoles(t *testing.T, c *sql.Conn) map[string]trialRole {
	t.Helper()
	rows, err := c.QueryContext(context.Background(), `SELECT name,
        json_array(kind,label,description,created_at,created_by,updated_at,updated_by),
        permissions,edited,base FROM main.roles ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]trialRole{}
	for rows.Next() {
		var name string
		var role trialRole
		if err := rows.Scan(&name, &role.fixed, &role.permissions, &role.edited, &role.base); err != nil {
			t.Fatal(err)
		}
		out[name] = role
	}
	if err := rows.Err(); err != nil || len(out) != 6 {
		t.Fatalf("role definitions=%d err=%v", len(out), err)
	}
	return out
}

func compareTrialRoles(t *testing.T, fresh, actual map[string]trialRole, split bool) {
	t.Helper()
	for name, want := range fresh {
		got, ok := actual[name]
		if !ok {
			t.Fatal("role missing")
		}
		if !split || name != "admin" {
			if got != want {
				t.Fatal("unexpected changed role definition")
			}
			continue
		}
		if got.fixed != want.fixed || got.edited != 1 || want.edited != 0 || got.base != want.permissions || want.base != "[]" {
			t.Fatal("split metadata drifted")
		}
		var all, remaining []string
		if json.Unmarshal([]byte(want.permissions), &all) != nil || json.Unmarshal([]byte(got.permissions), &remaining) != nil ||
			len(all) != 34 || len(remaining) != 29 {
			t.Fatal("unexpected admin split size")
		}
		filtered := slices.DeleteFunc(all, func(p string) bool {
			switch p {
			case "accounts.manage", "accounts.read", "audit.manage", "audit.read", "security.manage":
				return true
			}
			return false
		})
		if !slices.Equal(filtered, remaining) {
			t.Fatal("unexpected admin split membership")
		}
	}
}

func TestTrialV15Chain(t *testing.T) {
	ctx := context.Background()
	ddl, err := os.ReadFile("../freshschema/fixture.sql")
	if err != nil || trialHash(string(ddl)) != "c1f9507c7b28bbb433b1e9c902cebf71c957134e8e7d7693039bb6a44ab7106e" {
		t.Fatal("fresh reference drifted")
	}
	var canonical []trialObject
	var fresh map[string]trialRole
	if err := memory(ctx, func(c *sql.Conn) error {
		exec(t, c, "BEGIN IMMEDIATE;\n"+string(ddl)+"\nINSERT INTO schema_version(version) VALUES(18); COMMIT")
		canonical, fresh = trialObjects(t, c), trialRoles(t, c)
		return integrity(ctx, c)
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		name  string
		split bool
	}{{"plain", false}, {"split", true}} {
		t.Run(mode.name, func(t *testing.T) {
			trialCopy(t, func(c *sql.Conn) {
				first, err := trialStep(ctx, c, mode.split)
				if err != nil || first.From != 15 || first.To != 16 || first.Accounts != 0 || first.Grants != 0 {
					t.Fatal("v16 preparation failed")
				}
				seeded := trialRoles(t, c)
				compareTrialRoles(t, fresh, seeded, mode.split)
				r, err := rehearse(ctx, c)
				if err != nil || r.From != 16 || r.To != 18 || len(r.Steps) != 2 ||
					!r.Steps[0].Advance || r.Steps[0].Version != 17 || !r.Steps[1].Advance || r.Steps[1].Version != 18 {
					t.Fatal("expected v17, then v18")
				}
				changes := count(t, c, "SELECT total_changes()")
				schemaCookie := count(t, c, "PRAGMA schema_version")
				for pass := 0; pass < 2; pass++ {
					if pass == 1 {
						again, err := rehearse(ctx, c)
						if err != nil || again.From != 18 || again.To != 18 || len(again.Steps) != 0 ||
							changes != count(t, c, "SELECT total_changes()") || schemaCookie != count(t, c, "PRAGMA schema_version") {
							t.Fatal("repeat rehearsal changed v18")
						}
					}
					if !slices.Equal(canonical, trialObjects(t, c)) || integrity(ctx, c) != nil {
						t.Fatal("v18 catalogue or integrity drift")
					}
					// Inspect only table names in the pinned fresh reference,
					// never unverified incoming strings. This checks all grant
					// and account tables, not just the two primary role tables.
					expected := map[string]int{"schema_version": 6, "sqlite_sequence": 3, "teams": 1, "projects": 1, "environments": 1, "roles": 6}
					for _, obj := range canonical {
						if obj[0] != "table" {
							continue
						}
						name := obj[1]
						if count(t, c, `SELECT count(*) FROM main."`+strings.ReplaceAll(name, `"`, `""`)+`"`) != expected[name] {
							t.Fatalf("unexpected population in %s", name)
						}
					}
					var stamps string
					if c.QueryRowContext(ctx, "SELECT group_concat(version,',' ORDER BY version) FROM schema_version").Scan(&stamps) != nil ||
						stamps != "13,14,15,16,17,18" {
						t.Fatal("unexpected ledger")
					}
					compareTrialRoles(t, seeded, trialRoles(t, c), false)
				}
				t.Log("405 exact structural objects, six unchanged v16 definitions, no accounts or grants, repeated v18 is a no-op")
			})
		})
	}
}
