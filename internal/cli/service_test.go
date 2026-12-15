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

func TestServiceArgumentsBeforeSnapshot(t *testing.T) {
	for _, cmd := range []string{"service --help", "--json service list -h"} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) ||
			!strings.Contains(invoke(t, nil, 0, args...), "service list --snapshot --app APP") {
			t.Fatal("help should not open a file")
		}
	}
	for _, cmd := range []string{
		"service", "service list", "service list --snapshot", "service list --app x.test",
		"service start PRIVATE", "service logs --app x.test", "service list --snapshot=yes --app x.test",
		"service list --snapshot --app x.test --snapshot", "service list --snapshot --app x.test PRIVATE",
		"service list --snapshot --app x.test --app x.test", "service list --snapshot --app x.test --live",
		"service list --snapshot --app x.test --enabled true", "service list --snapshot --app x.test --enabled=",
		"service list --snapshot --app x.test --enabled yes --enabled=no",
		"service list --snapshot --app x.test --status=", "service list --snapshot --app x.test --status=running",
		"service list --snapshot --app x.test --status failed --status active",
		"service list --snapshot --app x.test --project PRIVATE",
	} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("invalid command opened a snapshot: %v", args)
		}
		invoke(t, nil, 2, args...)
	}
	for _, app := range []string{"", " ", "*.test", "app.example.test:80", "https://PRIVATE.test", "127.0.0.1", "app.test\n"} {
		args := []string{"--json", "service", "list", "--snapshot", "--app", app}
		if cli.NeedsSnapshot(args) {
			t.Fatalf("invalid app opened a snapshot: %q", app)
		}
		invoke(t, nil, 1, args...)
	}
	if cli.RequiresOwnedSnapshot([]string{"--json", "domain", "list", "x.test"}) {
		t.Fatal("changed another command's file contract")
	}
}

func TestServiceTableAndFailures(t *testing.T) {
	script, err := os.ReadFile("../state/testdata/service_inventory.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := snapshot(t, false, string(script))
	args := strings.Fields("service list --snapshot --app app.example.test --enabled=no --status active")
	if !cli.RequiresOwnedSnapshot(args) || !cli.NeedsSnapshot(args) {
		t.Fatal("private copy checks missing")
	}
	got := invoke(t, db, 0, args...)
	for _, want := range []string{"snapshot, not live health", "api@green", "no", "active", "Total: 1 records"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "api@blue") || strings.Contains(got, "other-app") {
		t.Fatal("unscoped output")
	}
	if !strings.Contains(invoke(t, db, 0, "service", "list", "--snapshot", "--app=static.example.test"), "No matching linked records.") {
		t.Fatal("no empty table message")
	}
	invoke(t, db, 1, "service", "list", "--snapshot", "--app=absent.test", "--json")
	// A corrupt inactive record is a failure even when only active records
	// were requested. No partial output or offending value is allowed.
	for _, ddl := range []string{"", string(script) + "UPDATE services SET status='PRIVATE' WHERE id=4;"} {
		invoke(t, snapshot(t, false, ddl), 1, args...)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, stderr bytes.Buffer
	if cli.Run(ctx, db, args, &out, &stderr) != 130 || out.Len() != 0 {
		t.Fatal("cancelled query returned data")
	}
	if cli.Run(context.Background(), db, args, badWriter{}, &stderr) != 1 || strings.Contains(stderr.String(), "PRIVATE") {
		t.Fatal("output failure was not sanitized")
	}
}
