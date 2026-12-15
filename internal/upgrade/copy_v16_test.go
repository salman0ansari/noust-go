// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"
)

func TestUpgradeCopyV16Strict(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, sql string
		allowed   bool
	}{
		{"baseline", "", true},
		{"older stamp", "INSERT INTO schema_version(version) VALUES(15)", false},
		{"newer stamp", "INSERT INTO schema_version(version) VALUES(17)", false},
		{"premature v17 table", ladder[0].objects[0].ddl, false},
		{"premature v18 table", ladder[1].objects[0].ddl, false},
		{"premature v18 column", "ALTER TABLE approval_requests ADD COLUMN caller TEXT", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := memory(ctx, func(db *sql.Conn) error {
				exec(t, db, fixture)
				if tc.sql != "" {
					exec(t, db, tc.sql)
				}
				before := count(t, db, "SELECT total_changes()")
				checked := checkCopyV16(ctx, db)
				if (checked == nil) != tc.allowed || count(t, db, "SELECT total_changes()") != before {
					t.Fatalf("strict v16 checked=%v, wanted acceptance=%v", checked, tc.allowed)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradeCopyV16DoesNotEmitIntermediate(t *testing.T) {
	raw, err := os.Open("testdata/upgrade_copy_v16.db.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	z, err := gzip.NewReader(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	input, err := io.ReadAll(io.LimitReader(z, MaxSnapshotBytes+1))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(input)
	if hex.EncodeToString(h[:]) != CopyFixtureV16SHA256 ||
		CopyFixtureVersion(CopyFixtureV16SHA256) != 16 || CopyFixtureVersion(CopyFixtureSHA256) != 17 {
		t.Fatal("exact fixture identity drift")
	}
	original := bytes.Clone(input)
	ctx := context.Background()
	calls := 0
	out, err := makeFixtureCopy(ctx, input, func() error {
		calls++
		return errors.New("synthetic failure after committed private v17")
	})
	if calls != 1 || err != ErrMigration || out != nil || !bytes.Equal(input, original) {
		t.Fatalf("between-step failure leaked an intermediate copy: calls=%d, err=%v", calls, err)
	}
	out, err = MakeFixtureCopy(ctx, input)
	if err != nil || bytes.Equal(input, out) || !bytes.Equal(input, original) {
		t.Fatalf("v16 copy failed or changed the input: %v", err)
	}
	if err := VerifyFixtureCopy(ctx, out); err != nil {
		t.Fatalf("fresh final v18 copy invalid: %v", err)
	}
}
