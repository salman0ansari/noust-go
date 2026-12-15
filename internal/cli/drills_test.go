// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/cli"
)

func TestDrillsBeforeOpen(t *testing.T) {
	for _, raw := range []string{"backup", "backup drill app.test", "backup stage-local -", "backup inspect-local -"} {
		if cli.Handles(strings.Fields(raw)) {
			t.Fatal("read command intercepted another backup verb")
		}
	}
	for _, raw := range []string{"backup drills --help", "--json backup drills -h"} {
		args := strings.Fields(raw)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) || !strings.Contains(invoke(t, nil, 0, args...), "backup drills DOMAIN") {
			t.Fatal("help should explain the private report without a file")
		}
	}
	for _, bad := range []string{
		"", "--json", "--limit 1", "-", "--all", "--latest", "app.test PRIVATE",
		"app.test --backup-id PRIVATE", "app.test --limit", "app.test --limit=",
		"app.test --limit 0", "app.test --limit 101", "app.test --limit +1",
		"app.test --limit -1", "app.test --limit=01", "app.test --limit=1.0",
		"app.test --limit 123456789012345678901", "app.test --limit 1 --limit=1",
		"app.test --json --json", "app.test --run", "app.test --report", "app.test --output PRIVATE",
	} {
		args := append([]string{"backup", "drills"}, strings.Fields(bad)...)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("would open file on invalid args %q", bad)
		}
		invoke(t, nil, 2, args...)
	}
	for _, bad := range []string{"", "123.456", "*.test", "app.test:443", "https://PRIVATE.test", "PRIVATE\x1b[0m"} {
		args := []string{"backup", "drills", bad}
		if cli.NeedsSnapshot(args) {
			t.Fatal("would open a file on invalid owner")
		}
		invoke(t, nil, 1, args...)
	}
}

func TestDrillsRecordedOnly(t *testing.T) {
	overlay, err := os.ReadFile("../state/testdata/drills.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := snapshot(t, false, string(overlay))
	const brief = `{"snapshot":true,"scope":"domain_history","historical_ownership_verified":false,
    "domain":"app.example.test","items":[{"id":5,"domain":"app.example.test","trigger":"manual",
    "recorded_ok":false,"started_at":"2026-01-03T03:01:00+00:00","finished_at":"2026-01-03T03:01:01+00:00",
    "duration_seconds":1}],"last_ok_id":4,"last_ok_at":"2026-01-03T03:00:05+00:00"}`
	for _, raw := range []string{
		"backup drills APP.EXAMPLE.TEST --json --limit 1",
		"--json backup drills --limit=1 app.example.test",
		"backup drills --limit=1 app.example.test --json",
	} {
		args := strings.Fields(raw)
		if !cli.RequiresOwnedSnapshot(args) || !cli.NeedsSnapshot(args) {
			t.Fatal("owner checks missing")
		}
		checkJSON(t, db, brief, args...)
	}
	checkJSON(t, db, `{"snapshot":true,"scope":"domain_history","historical_ownership_verified":false,
        "domain":"idle.example.test","items":[],"last_ok_at":null,"last_ok_id":null}`,
		"backup", "drills", "idle.example.test", "--json")
	text := invoke(t, db, 0, "backup", "drills", "app.example.test", "--limit", "1")
	for _, word := range []string{"Domain history only", "Latest recorded success by ID: #4", "03:00:05+00:00", "failed", "manual"} {
		if !strings.Contains(text, word) {
			t.Fatalf("missing %q: %s", word, text)
		}
	}
	if strings.Contains(text, "schedule") || strings.Contains(text, "passed") {
		t.Fatal("limit omitted")
	}
	none := invoke(t, db, 0, "backup", "drills", "other.example.test")
	if !strings.Contains(none, "No recorded success") || strings.Contains(none, "#4") ||
		!strings.Contains(invoke(t, db, 0, "backup", "drills", "idle.example.test"), "No recorded drills.") {
		t.Fatal("incorrect empty or no-success summary")
	}
	invoke(t, db, 1, "backup", "drills", "offline.test")
	invoke(t, db, 1, "backup", "drills", "static.example.test")
	args := strings.Fields("backup drills app.example.test --limit 1")
	for _, extra := range []string{"", string(overlay) + "UPDATE restore_drills SET trigger='PRIVATE' WHERE id=1;"} {
		invoke(t, snapshot(t, false, extra), 1, args...)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, stderr bytes.Buffer
	if cli.Run(ctx, db, args, &out, &stderr) != 130 || out.Len() != 0 {
		t.Fatal("cancelled query returned data")
	}
	for _, a := range [][]string{args, append(args, "--json")} {
		if cli.Run(context.Background(), db, a, badWriter{}, &stderr) != 1 || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatal("report output failure not sanitized")
		}
	}
}

func TestDrillsDefaultWindow(t *testing.T) {
	overlay, err := os.ReadFile("../state/testdata/drills.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := snapshot(t, false, string(overlay)+`
      WITH RECURSIVE additions(n) AS (VALUES (6) UNION ALL SELECT n+1 FROM additions WHERE n<107)
      INSERT INTO restore_drills(id,app_domain,trigger,ok,started_at,finished_at,report)
      SELECT n,'app.example.test','schedule',0,'2026-01-03T03:01:00+00:00','2026-01-03T03:01:01+00:00','PRIVATE'
      FROM additions;`)
	for _, tc := range []struct {
		extra string
		count int
	}{{"", 10}, {"--limit 1", 1}, {"--limit=100", 100}} {
		body := invoke(t, db, 0, strings.Fields("backup drills app.example.test --json "+tc.extra)...)
		var result struct {
			Last  int `json:"last_ok_id"`
			Items []struct {
				ID int `json:"id"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(body), &result) != nil || result.Last != 4 || len(result.Items) != tc.count {
			t.Fatal("limit must never hide the latest success")
		}
		for i, item := range result.Items {
			if item.ID != 107-i {
				t.Fatal("not newest ID first")
			}
		}
	}
}
