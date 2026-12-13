// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/cli"
)

func TestDomainList(t *testing.T) {
	script, err := os.ReadFile("../state/testdata/domains.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := snapshot(t, false, string(script))
	const recorded = `{"snapshot":true,"app":"app.example.test","synthesized_primary":false,"items":[
	    {"domain":"app.example.test","kind":"primary","enabled":true},
	    {"domain":"z.example.test","kind":"alias","enabled":true},
	    {"domain":"*.app.example.test","kind":"alias","enabled":false},
	    {"domain":"old.example.test","kind":"redirect","enabled":false},
	    {"domain":"www.example.test","kind":"redirect","enabled":true}
	]}`
	checkJSON(t, db, recorded, "--json", "domain", "list", "APP.EXAMPLE.TEST")
	checkJSON(t, db, recorded, "domain", "list", "app.example.test", "--json")
	checkJSON(t, db, `{"snapshot":true,"app":"legacy.example.test","synthesized_primary":true,"items":[
	    {"domain":"legacy.example.test","kind":"primary","enabled":true},
	    {"domain":"legacy-old.example.test","kind":"redirect","enabled":true}
	]}`, "domain", "list", "--json", "--", "legacy.example.test")
	rows := invoke(t, db, 0, "domain", "list", "app.example.test")
	if rows != invoke(t, db, 0, "domain", "list", "app.example.test") ||
		strings.Contains(rows, "60001") || strings.Contains(rows, "inferred") {
		t.Fatal("expected deterministic recorded names only")
	}
	text := strings.Join(strings.Fields(rows), " ")
	for _, want := range []string{"snapshot, no live checks", "*.app.example.test alias no recorded", "www.example.test redirect yes recorded"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if !strings.Contains(invoke(t, db, 0, "domain", "list", "static.example.test"), "inferred from app") {
		t.Fatal("fallback primary was not labelled")
	}
	for _, unknown := range []string{"missing.example.test", "z.example.test"} {
		if !strings.Contains(invoke(t, db, 1, "domain", "list", unknown, "--json"), "not found") {
			t.Fatal("unknown applications and aliases must not be treated as owners")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, diagnostic bytes.Buffer
	if cli.Run(ctx, db, []string{"domain", "list", "app.example.test"}, &out, &diagnostic) != 130 ||
		out.Len() != 0 || diagnostic.String() != "Cancelled\n" {
		t.Fatal("cancellation did not stop the command")
	}
	for _, setup := range []string{
		"",
		string(script) + "UPDATE domains SET domain='PRIVATE/path' WHERE id=5",
		string(script) + `
		    WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<2048)
		    INSERT INTO domains(app_id,domain,kind) SELECT 2,'extra-'||n||'.test','alias' FROM seq;`,
	} {
		bad := snapshot(t, false, setup)
		if !strings.Contains(invoke(t, bad, 1, "domain", "list", "app.example.test", "--json"), "unavailable") {
			t.Fatal("missing, oversized or corrupt domain inventory should be refused")
		}
	}
}

func TestDomainArgumentsBeforeSnapshot(t *testing.T) {
	for _, cmd := range []string{"domain -h", "domain list --help"} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) || !strings.Contains(invoke(t, nil, 0, args...), "domain list APP") {
			t.Fatal("help must be available without a snapshot")
		}
	}
	for _, cmd := range []string{
		"domain", "domain list", "domain list a b", "domain list --json", "domain list a --refresh",
		"domain add PRIVATE", "domain remove PRIVATE", "domain disable PRIVATE", "domain list a --token PRIVATE",
		"domain check a", "domain list a --limit=1", "domain list a --team=demo", "domain list a --port 80",
	} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("unexpected command acceptance: %s", cmd)
		}
		invoke(t, nil, 2, args...)
	}
	for _, invalid := range []string{"*.example.test", "https://PRIVATE@app", "app:123", "app/path", "127.0.0.1", "a\nb"} {
		args := []string{"domain", "list", invalid}
		if cli.NeedsSnapshot(args) {
			t.Fatal("invalid selector should not open a file")
		}
		invoke(t, nil, 1, args...)
	}
}
