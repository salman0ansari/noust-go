// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

const ownerCompactPin = "8ac1b841e89d2500558ac7c0b15769f0ab39aadc10b3850b57c31ae1d60690e3"

func ownerFixture(t *testing.T, name, pin string) []byte {
	t.Helper()
	file, err := os.Open("testdata/upgrade_profile_v17_" + strings.ReplaceAll(name, "-", "_") + ".db.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	b, err := io.ReadAll(io.LimitReader(z, MaxOwnerCopyBytes+1))
	if err != nil || len(b) > MaxOwnerCopyBytes || copyV15Hash(string(b)) != pin {
		t.Fatal("independent synthetic owner fixture digest mismatch")
	}
	return b
}

func ownerOracleEqual(t *testing.T, expected json.RawMessage, actual any) {
	t.Helper()
	b, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	var a, e any
	if json.Unmarshal(b, &a) != nil || json.Unmarshal(expected, &e) != nil || !reflect.DeepEqual(a, e) {
		t.Fatal("owner projection differs from independently saved Python oracle")
	}
}

func TestSyntheticOwnerCopyMatchesIndependentGraphs(t *testing.T) {
	raw, err := os.ReadFile("testdata/upgrade_profile_v17.expected.json")
	if err != nil || copyV15Hash(string(raw)) != "b7b3742854ffd2bb8b9bf601d4c4d641efa60c24c55d0e4d47b2e123057a1e8c" {
		t.Fatal("independent logical oracle is not its reviewed version")
	}
	var oracle struct {
		Cases []struct {
			ID       string
			Pin      string `json:"source_sha256"`
			Eligible bool   `json:"profile_eligible"`
			Out      struct {
				Hash      string `json:"schema_canonical_sha256"`
				Objects   int
				Owners    map[string]json.RawMessage
				Stamp     json.RawMessage `json:"source_stamps"`
				Sequences json.RawMessage
			} `json:"logical_v18"`
		}
	}
	if json.Unmarshal(raw, &oracle) != nil || len(oracle.Cases) != 3 {
		t.Fatal("unexpected independent oracle shape")
	}
	for _, item := range oracle.Cases {
		t.Run(item.ID, func(t *testing.T) {
			original := ownerFixture(t, item.ID, item.Pin)
			pinBefore := copyV15Hash(string(original))
			ctx := context.Background()
			out, proof, err := MakeSyntheticV17OwnerCopy(ctx, original, item.Pin)
			if copyV15Hash(string(original)) != pinBefore {
				t.Fatal("source bytes changed")
			}
			if !item.Eligible {
				if out != nil || err != ErrSchema {
					t.Fatalf("ineligible typed graph was not refused: %v", err)
				}
				return
			}
			if err != nil || item.Out.Hash != ownerV18Catalogue || item.Out.Objects != 405 || bytes.Equal(original, out) {
				t.Fatalf("trusted synthetic graph did not produce a fresh v18 image: %v", err)
			}
			if err := proof.Verify(ctx, out); err != nil {
				t.Fatalf("sealed synthetic v18 image did not reopen: %v", err)
			}
			encode := func(rows []ownerRow, parent bool) [][]any {
				out := make([][]any, 0, len(rows))
				for _, row := range rows {
					r := []any{row.id}
					if parent {
						r = append(r, row.parent)
					}
					out = append(out, append(r, row.slug, row.name, row.created, nil))
				}
				return out
			}
			ownerOracleEqual(t, item.Out.Owners["teams"], encode(proof.graph.teams, false))
			ownerOracleEqual(t, item.Out.Owners["projects"], encode(proof.graph.projects, true))
			ownerOracleEqual(t, item.Out.Owners["environments"], encode(proof.graph.envs, true))
			ownerOracleEqual(t, item.Out.Stamp, [][]any{{16, proof.graph.stamps[0]}, {17, proof.graph.stamps[1]}})
			ownerOracleEqual(t, item.Out.Sequences, [][]any{
				{"environments", proof.graph.sequence[2]}, {"projects", proof.graph.sequence[1]}, {"teams", proof.graph.sequence[0]},
			})
		})
	}
}

// Test-only mutation of known synthetic fixtures; production never loads
// source bytes into the writable destination.
func ownerMutatedFixture(t *testing.T, change string) []byte {
	t.Helper()
	source := ownerFixture(t, "compact", ownerCompactPin)
	ctx := context.Background()
	var img []byte
	if err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, source); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, change); err != nil {
			return err
		}
		return db.Raw(func(raw any) error {
			var err error
			img, err = raw.(*sqlite3.SQLiteConn).Serialize("main")
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	return img
}

func TestSyntheticOwnerCopyRefusesUnrelatedOrUntypedRows(t *testing.T) {
	for name, sql := range map[string]string{
		"off-profile row":    `INSERT INTO installed_software(component,installed_at,via) VALUES ('test','synthetic','fixture')`,
		"unknown catalogue":  `CREATE TABLE fixture_surplus(id INTEGER PRIMARY KEY)`,
		"typed sequence":     `UPDATE sqlite_sequence SET seq='37' WHERE name='teams'`,
		"creator identity":   `UPDATE teams SET created_by='synthetic-forbidden-marker'`,
		"noncanonical stamp": `UPDATE schema_version SET applied_at='2026-01-15T08:00:00' WHERE version=16`,
		"sequence headroom":  `UPDATE sqlite_sequence SET seq=1 WHERE name='teams'`,
	} {
		t.Run(name, func(t *testing.T) {
			img := ownerMutatedFixture(t, sql)
			pin := copyV15Hash(string(img))
			out, _, err := MakeSyntheticV17OwnerCopy(context.Background(), img, pin)
			if err != ErrSchema || out != nil || copyV15Hash(string(img)) != pin {
				t.Fatalf("invalid profile was not refused atomically: %v", err)
			}
		})
	}
}

func TestSyntheticOwnerCopyDoesNotCarryDeletedBytes(t *testing.T) {
	const canary = "synthetic-deleted-byte-witness-not-a-live-value"
	src := ownerMutatedFixture(t, "PRAGMA secure_delete=OFF; "+
		"INSERT INTO installed_software(component,packages,installed_at,via) VALUES('test','padding "+strings.Repeat(canary, 3)+"','synthetic','fixture'); "+
		"DELETE FROM installed_software WHERE component='test'")
	if !bytes.Contains(src, []byte(canary)) {
		t.Fatal("test-only source does not contain its deleted-byte witness")
	}
	out, proof, err := MakeSyntheticV17OwnerCopy(context.Background(), src, copyV15Hash(string(src)))
	if err != nil || bytes.Contains(out, []byte(canary)) {
		t.Fatalf("fresh typed rebuild failed or retained unallocated source bytes: %v", err)
	}
	if err := proof.Verify(context.Background(), out); err != nil {
		t.Fatal(err)
	}
}

func TestSyntheticOwnerSourcePolicyAllowsOnlyBoundedReads(t *testing.T) {
	p := ownerReadPolicy{tables: map[string]bool{"apps": true, "teams": true}}
	if p.permits(sqlite3.SQLITE_READ, "teams", "name", "main") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_PRAGMA, "integrity_check", "1", "main") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_FUNCTION, "", "datetime", "") == sqlite3.SQLITE_OK {
		t.Fatal("source data or integrity reads were allowed before full catalogue verification")
	}
	p.typed = true
	if p.permits(sqlite3.SQLITE_READ, "apps", "", "main") != sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_READ, "apps", "domain", "main") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_FUNCTION, "", "load_extension", "") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_FUNCTION, "", "datetime", "") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_UPDATE, "teams", "name", "main") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_ATTACH, "temp", "", "") == sqlite3.SQLITE_OK ||
		p.permits(sqlite3.SQLITE_PRAGMA, "query_only", "OFF", "") == sqlite3.SQLITE_OK {
		t.Fatal("source policy does not confine unrelated, writable or extension access")
	}
}

func TestSyntheticOwnerCanonicalDefaultsOnlyForFixedReads(t *testing.T) {
	ctx := context.Background()
	source := ownerFixture(t, "compact", ownerCompactPin)
	err := memory(ctx, func(trusted *sql.Conn) error {
		if _, err := trusted.ExecContext(ctx, copyV16Catalogue); err != nil {
			return err
		}
		if step, err := apply(ctx, trusted, ladder[0]); err != nil || !step.Advance {
			return ErrMigration
		}
		tables, err := ownerCatalogue(ctx, trusted, 17)
		if err != nil {
			return err
		}
		return withOwnerQuarantine(ctx, source, 17, tables, func(db *sql.Conn, policy *ownerReadPolicy) error {
			if err := noUnrelatedOwnerRows(ctx, db, tables); err != nil {
				return err
			}
			var graph ownerGraph
			if graph.readStamps(ctx, db, 17, nil) != ErrSchema {
				t.Fatal("bundled SQLite permitted the fixed ledger projection without its scoped default")
			}
			if err := ownerIntegrity(ctx, db, policy); err != nil {
				t.Fatal("scoped integrity check failed")
			}
			if err := graph.readStamps(ctx, db, 17, policy); err != nil {
				t.Fatal("scoped fixed ledger projection failed")
			}
			var result string
			if policy.canonicalDefaults || db.QueryRowContext(ctx, "SELECT datetime('now')").Scan(&result) == nil ||
				graph.readStamps(ctx, db, 17, nil) != ErrSchema {
				t.Fatal("canonical default authorization escaped a fixed query")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal("could not verify the fixed synthetic catalogue and bounded source fixture")
	}
}
