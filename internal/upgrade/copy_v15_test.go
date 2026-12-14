//go:build cgo

// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/mattn/go-sqlite3"
)

func exactV15CopyInput(t *testing.T) []byte {
	t.Helper()
	compressed, err := os.ReadFile("testdata/upgrade_copy_v15.db.gz")
	if err != nil || copyV15Hash(string(compressed)) != "e00a27f2db3fa020cfbbecc714ba05e09b331b8da413370bdba84e7bfa2cd73a" {
		t.Fatal("compressed oracle input drifted")
	}
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, MaxSnapshotBytes+1))
	if err != nil || len(b) != 1335296 || copyV15Hash(string(b)) != CopyFixtureV15SHA256 {
		t.Fatal("raw oracle input drifted")
	}
	return b
}

func TestUpgradeCopyV15ExactProfile(t *testing.T) {
	input := exactV15CopyInput(t)
	before := bytes.Clone(input)
	ctx := context.Background()
	if CopyFixtureVersion(CopyFixtureV15SHA256) != 15 ||
		CopyFixtureVersion(CopyFixtureV16SHA256) != 16 ||
		CopyFixtureVersion(CopyFixtureSHA256) != 17 ||
		CopyFixtureVersion(copyV15Hash("other")) != 0 {
		t.Fatal("allowlist drift")
	}
	output, err := MakeFixtureCopy(ctx, input)
	if err != nil || bytes.Equal(input, output) || !bytes.Equal(before, input) {
		t.Fatalf("failed to create private copy or input changed: %v", err)
	}
	if VerifyV15FixtureCopy(ctx, output) != nil || VerifyFixtureCopy(ctx, output) == nil {
		t.Fatal("closed verification confused v15-derived and v16/v17-derived copies")
	}
	for _, tc := range []struct{ name, stmt string }{
		{"role values", "UPDATE roles SET label='Different' WHERE name='owner'"},
		{"nonempty unrelated table", "INSERT INTO installed_software(component,installed_at,via) VALUES('synthetic','2026-01-02','test')"},
		{"historical timestamp", "UPDATE schema_version SET applied_at='2026-01-03 03:04:05' WHERE version=14"},
		{"invalid final timestamp", "UPDATE schema_version SET applied_at='bad' WHERE version=18"},
		{"ledger gap", "DELETE FROM schema_version WHERE version=17"},
		{"owner changed", "UPDATE teams SET name='Other'"},
		{"owner assigned", "UPDATE projects SET created_by='test-identity'"},
		{"sequence changed", "UPDATE sqlite_sequence SET seq=2 WHERE name='teams'"},
		{"missing object", "DROP TABLE installed_software"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := memory(ctx, func(c *sql.Conn) error {
				if err := load(ctx, c, output); err != nil {
					return err
				}
				if !checkCopyV15Stage(ctx, c, 18) {
					t.Fatal("pristine v18 profile rejected")
				}
				exec(t, c, tc.stmt)
				if checkCopyV15Stage(ctx, c, 18) {
					t.Fatal("changed copy passed")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	bad := bytes.Clone(input)
	bad[len(bad)-1] ^= 1
	if b, err := MakeFixtureCopy(ctx, bad); b != nil || err != ErrSnapshot {
		t.Fatal("modified input with same file header accepted")
	}
	calls := 0
	if b, err := makeFixtureCopy(ctx, input, func() error {
		calls++
		return errors.New("synthetic failure after committed private v17")
	}); b != nil || err != ErrMigration || calls != 1 || !bytes.Equal(before, input) {
		t.Fatal("mid-chain failure emitted a copy or changed the input")
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	if b, err := makeFixtureCopy(cancelled, input, func() error {
		cancel()
		return nil
	}); b != nil || err != context.Canceled || !bytes.Equal(before, input) {
		t.Fatal("mid-chain cancellation emitted a copy or changed the input")
	}
}

func TestUpgradeCopyV15PrivateV16Rollback(t *testing.T) {
	input := exactV15CopyInput(t)
	ctx := context.Background()
	for _, failure := range []string{"index", "seed", "stamp", "commit", "ignored commit"} {
		t.Run(failure, func(t *testing.T) {
			if err := memory(ctx, func(c *sql.Conn) error {
				if err := load(ctx, c, input); err != nil {
					return err
				}
				hit := false
				authorizer := func(op int, name, _, _ string) int {
					if !(failure == "index" && op == sqlite3.SQLITE_CREATE_INDEX && name == "idx_source_forwards_state" ||
						failure == "seed" && op == sqlite3.SQLITE_INSERT && name == "roles" ||
						failure == "stamp" && op == sqlite3.SQLITE_INSERT && name == "schema_version" ||
						(failure == "commit" || failure == "ignored commit") && op == sqlite3.SQLITE_TRANSACTION && name == "COMMIT") {
						return sqlite3.SQLITE_OK
					}
					hit = true
					if failure == "ignored commit" {
						return sqlite3.SQLITE_IGNORE
					}
					return sqlite3.SQLITE_DENY
				}
				set := func(f func(int, string, string, string) int) error {
					return c.Raw(func(raw any) error {
						raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(f)
						return nil
					})
				}
				if err := set(authorizer); err != nil {
					return err
				}
				step := applyCopyV16(ctx, c)
				if err := set(nil); err != nil {
					return err
				}
				if !hit || step != ErrMigration || !copyTransaction(c, false) || !checkCopyV15Stage(ctx, c, 15) {
					t.Fatalf("not an exact private rollback: hit=%v err=%v", hit, step)
				}
				if err := applyCopyV16(ctx, c); err != nil || !checkCopyV15Stage(ctx, c, 16) {
					t.Fatalf("retry did not commit the plain role seed: %v", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
