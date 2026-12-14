// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"database/sql"
	"testing"
)

func TestUpgradeCopyStrictV17(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, sql string
		want      bool
	}{
		{"exact v17", "", true},
		{"v16 stamped", "DELETE FROM schema_version WHERE version=17", false},
		{"partial v17", "DROP TABLE installed_software", false},
		{"partial v18 object", ladder[1].objects[0].ddl, false},
		{"partial v18 column", "ALTER TABLE approval_requests ADD COLUMN caller TEXT", false},
		{"v18 stamped", "INSERT INTO schema_version(version) VALUES(18)", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := memory(ctx, func(db *sql.Conn) error {
				exec(t, db, fixture)
				if _, err := apply(ctx, db, ladder[0]); err != nil {
					return err
				}
				if tc.sql != "" {
					exec(t, db, tc.sql)
				}
				before := count(t, db, "SELECT total_changes()")
				if got := checkCopyV17(ctx, db); (got == nil) != tc.want {
					t.Fatalf("strict profile acceptance %v; want %v", got, tc.want)
				}
				if count(t, db, "SELECT total_changes()") != before {
					t.Fatal("profile check mutated the database")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradeCopyRejectsAlteredOrOtherImage(t *testing.T) {
	ctx := context.Background()
	img := image(t, nil)
	if got, err := MakeFixtureCopy(ctx, img); got != nil || err != ErrSnapshot {
		t.Fatalf("unreviewed source got bytes or wrong error: %v", err)
	}
	if err := VerifyFixtureCopy(ctx, []byte("not a standalone image")); err != ErrSnapshot {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := MakeFixtureCopy(canceled, img); got != nil || err != context.Canceled {
		t.Fatalf("canceled source got bytes or wrong error: %v", err)
	}
}
