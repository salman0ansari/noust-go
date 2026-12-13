// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func domainSnapshot(t *testing.T, script string) string {
	t.Helper()
	return testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(script); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDomainInventory(t *testing.T) {
	script, err := os.ReadFile("testdata/domains.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := domainSnapshot(t, string(script))
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, path)
	s := openSnapshot(t, path)
	ctx := context.Background()
	for _, tc := range []struct {
		app      string
		inferred bool
		want     []DomainRecord
	}{
		{"app.example.test", false, []DomainRecord{
			{"app.example.test", "primary", true},
			{"z.example.test", "alias", true},
			{"*.app.example.test", "alias", false},
			{"old.example.test", "redirect", false},
			{"www.example.test", "redirect", true},
		}},
		{"legacy.example.test", true, []DomainRecord{
			{"legacy.example.test", "primary", true},
			{"legacy-old.example.test", "redirect", true},
		}},
		{"static.example.test", true, []DomainRecord{{"static.example.test", "primary", true}}},
		{"z.example.test", false, []DomainRecord{}}, // An alias is not an application.
		{"missing.example.test", false, []DomainRecord{}},
	} {
		got, err := s.ListDomains(ctx, " "+strings.ToUpper(tc.app)+" ")
		if err != nil || !got.Snapshot || got.App != tc.app || got.SynthesizedPrimary != tc.inferred ||
			got.Items == nil || !slices.Equal(got.Items, tc.want) {
			t.Fatalf("wrong captured names for %s: %+v %v", tc.app, got, err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ListDomains(cancelled, "app.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListDomains(ctx, "app.example.test"); !errors.Is(err, ErrRead) {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 || fileDigest(t, path) != before {
		t.Fatal("read changed snapshot or created sidecars")
	}
}

// No certificate, port, creation time or service information is necessary.
const domainMetadata = `CREATE TABLE domains(
    id INTEGER PRIMARY KEY, app_id INTEGER, domain TEXT, kind TEXT, enabled INTEGER
);`

func TestDomainNameBounds(t *testing.T) {
	ctx := context.Background()
	longest := strings.Repeat("a.", 126) + "b"
	path := domainSnapshot(t, domainMetadata+
		"INSERT INTO domains VALUES(1,2,'*."+longest+"','alias',1);")
	db := openSnapshot(t, path)
	got, err := db.ListDomains(ctx, "app.example.test")
	if err != nil || len(got.Items) != 2 || got.Items[1].Domain != "*."+longest {
		t.Fatal("wildcard over a 253-byte base must work")
	}
	for _, bad := range []string{
		"", "a..b", "*.a.test", "app.example.test\n", "127.0.0.1", "https://PRIVATE@app.example.test",
		"host/name", "host:80", "K.example.test", "-ab", "ab-", strings.Repeat("x", 64), longest + "a",
	} {
		if _, err := db.ListDomains(ctx, bad); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal("invalid app name did not fail closed")
		}
	}
}

func TestDomainInventoryUnavailable(t *testing.T) {
	ctx := context.Background()
	for _, schema := range []string{
		"",
		"CREATE VIEW domains AS SELECT 1 AS id",
		domainMetadata + "ALTER TABLE domains DROP COLUMN enabled",
		strings.Replace(domainMetadata, "kind TEXT", "kind TEXT AS ('PRIVATE') STORED", 1),
		strings.Replace(domainMetadata, "app_id INTEGER", "app_id TEXT", 1),
		domainMetadata + "ALTER TABLE apps RENAME COLUMN domain TO original; ALTER TABLE apps ADD COLUMN domain TEXT AS (original)",
	} {
		db := openSnapshot(t, domainSnapshot(t, schema))
		if got, err := db.ListDomains(ctx, "app.example.test"); !errors.Is(err, ErrSchema) || got.Items != nil {
			t.Fatal("missing, incomplete or derived table was not refused")
		}
	}
	for _, invalid := range []string{
		"(0,2,'a.test','alias',1)", "(2,2,'PRIVATE','alias',1)", "(2,2,'bad'||char(0),'alias',1)",
		"(2,2,'a..test','alias',1)", "(2,2,'https://PRIVATE@a.test','alias',1)", "(2,2,zeroblob(65536),'alias',1)",
		"(2,2,'*.test','redirect',1)", "(2,2,'*.*.test','alias',1)", "(2,2,'192.0.2.1','redirect',1)",
		"(2,2,'a.test','PRIVATE',1)", "(2,2,'a.test','alias',2)", "(2,2,'a.test','alias',0.5)",
		"(2,2,'a.test','alias',NULL)", "(2,2,'a.test','alias','PRIVATE')",
		"(2,2,'app.example.test','primary',0)", "(2,2,'a.test','primary',1)", "(2,2,'app.example.test','redirect',1)",
		"(2,2,'static.example.test','alias',1)", "(2,1,'app.example.test','alias',1)",
		"(2,1,'x.test','redirect',1)", "(2,2,'x.test','redirect',0)",
	} {
		script := domainMetadata + "INSERT INTO domains VALUES (1,2,'x.test','alias',1)," + invalid
		db := openSnapshot(t, domainSnapshot(t, script))
		got, err := db.ListDomains(ctx, "app.example.test")
		if !errors.Is(err, ErrRead) || got.Items != nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("invalid record %s must not leak a value or partial inventory", invalid)
		}
	}
}

func TestDomainInventoryLimitIncludesFallback(t *testing.T) {
	const seed = domainMetadata + `
	    CREATE UNIQUE INDEX by_name ON domains(domain);
	    CREATE INDEX by_owner ON domains(app_id);
	    WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<2047)
	    INSERT INTO domains SELECT n,2,'name-'||n||'.test','alias',1 FROM seq;`
	const explicit = "INSERT INTO domains VALUES(2048,2,'app.example.test','primary',1);"
	const extra = "INSERT INTO domains VALUES(2049,2,'extra.test','redirect',1);"
	for _, primary := range []string{"", explicit} {
		s := openSnapshot(t, domainSnapshot(t, seed+primary))
		got, err := s.ListDomains(context.Background(), "app.example.test")
		if err != nil || len(got.Items) != 2048 || got.SynthesizedPrimary != (primary == "") {
			t.Fatal("incorrect domain cap")
		}
		s = openSnapshot(t, domainSnapshot(t, seed+primary+extra))
		got, err = s.ListDomains(context.Background(), "app.example.test")
		if !errors.Is(err, ErrRead) || got.Items != nil {
			t.Fatal("over-limit inventory returned partial data")
		}
	}
}
