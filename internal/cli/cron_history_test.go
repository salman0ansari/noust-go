// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"os"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/cli"
)

// Exercise the CLI parser and the real immutable SQLite reader together.
// The harness in cli_test.go also asserts unchanged bytes, no sidecars and
// no PRIVATE canary in either output stream.
func TestCronHistory(t *testing.T) {
	setup, err := os.ReadFile("../state/testdata/cron_history.sql")
	if err != nil {
		t.Fatal(err)
	}
	const records = `
	DELETE FROM cron_once_history;
	INSERT INTO cron_once_history(id, name, command, app_domain, run_as, working_directory,
	  service, run_at, started_at, finished_at, result, exit_code, late, output, retired_at)
	VALUES
	  (9,'PRIVATE','PRIVATE','PRIVATE','PRIVATE','PRIVATE','PRIVATE',
	   '2001-01-02T06:15:00+05:30',NULL,NULL,'timeout',NULL,0,'PRIVATE','2001-01-02T00:46:05+00:00'),
	  (10,'PRIVATE2','PRIVATE','PRIVATE','PRIVATE','PRIVATE','PRIVATE',
	   '2001-01-02T06:15:00+05:30','2001-01-02T00:50:00+00:00','2001-01-02T00:50:03+00:00',
	   'exit-code',2,1,'PRIVATE','2001-01-02T00:50:04+00:00');`
	db := snapshot(t, false, string(setup)+records)
	const newest = `{"snapshot":true,"total":2,"days":30,"items":[{
	 "id":10,"run_at":"2001-01-02T06:15:00+05:30","started_at":"2001-01-02T00:50:00+00:00",
	 "finished_at":"2001-01-02T00:50:03+00:00","retired_at":"2001-01-02T00:50:04+00:00",
	 "result":"exit-code","ok":false,"exit_code":2,"late":true}]}`
	checkJSON(t, db, newest, "--json", "cron", "history", "--limit", "1")
	checkJSON(t, db, newest, "cron", "history", "--limit=1", "--json")
	both := invoke(t, db, 0, "cron", "history", "--json")
	if !strings.Contains(both, `"exit_code":null`) || both != invoke(t, db, 0, "cron", "history", "--limit=500", "--json") {
		t.Fatal("default page must preserve both records and nullable fields")
	}
	got := invoke(t, db, 0, "cron", "history")
	for _, want := range []string{"snapshot", "2001-01-02T06:15:00+05:30", "timeout", "exit-code", "yes", "Showing 2 of 2"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in recorded history: %s", want, got)
		}
	}
	if strings.Index(got, "exit-code") >= strings.Index(got, "timeout") {
		t.Fatal("equal run times must use descending ID order")
	}

	empty := snapshot(t, false, string(setup)+"\nDELETE FROM cron_once_history;")
	checkJSON(t, empty, `{"snapshot":true,"total":0,"days":30,"items":[]}`, "cron", "history", "--json")
	if !strings.Contains(invoke(t, empty, 0, "cron", "history"), "Showing 0 of 0") {
		t.Fatal("empty history was not reported")
	}
	for _, extra := range []string{"", string(setup) + records + "UPDATE cron_once_history SET result='PRIVATE' WHERE id=9;"} {
		bad := snapshot(t, false, extra)
		for _, tail := range [][]string{{}, {"--json"}} {
			if !strings.Contains(invoke(t, bad, 1, append([]string{"cron", "history"}, tail...)...), "unavailable") {
				t.Fatal("missing or invalid history is not an empty ledger")
			}
		}
	}
}

func TestCronHistoryArgumentBoundary(t *testing.T) {
	for _, cmd := range []string{"cron -h", "cron history --help"} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) || !strings.Contains(invoke(t, nil, 0, args...), "cron history") {
			t.Fatalf("help required a database: %s", cmd)
		}
	}
	for _, cmd := range []string{
		"cron", "cron list", "cron run PRIVATE", "cron create PRIVATE", "cron history PRIVATE", "cron history -- PRIVATE",
		"cron history --name=PRIVATE", "cron history --remote PRIVATE", "cron history --output", "cron history --limit",
		"cron history --limit 0", "cron history --limit=-1", "cron history --limit 501", "cron history --limit 3.2",
		"cron history --limit=2 --limit 1", "cron history --limit=99999999999999999999999",
	} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("should reject before opening a file: %s", cmd)
		}
		invoke(t, nil, 2, args...)
	}
}
