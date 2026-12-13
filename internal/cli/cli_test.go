// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/cli"
	"github.com/salman0ansari/noust-go/internal/state"
)

// End setup and remove write permission before opening through state.Open.
// All reads exercise the production, immutable SQLite path.
func snapshot(t *testing.T, extended bool, extra string) *state.Store {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "noust.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	setup, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	files := []string{"../state/testdata/snapshot.sql"}
	if extended {
		files = append(files, "testdata/organization.sql")
	}
	for _, file := range files {
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = setup.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := setup.Exec(extra); err != nil {
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Error("command changed snapshot contents")
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Error("command created sidecar files")
		}
	})
	return db
}

func invoke(t *testing.T, db *state.Store, want int, args ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	code := cli.Run(context.Background(), db, args, &out, &stderr)
	if code != want || strings.Contains(stderr.String()+out.String(), "PRIVATE") {
		t.Fatalf("args %v: got exit=%d out=%q stderr=%q", args, code, out.String(), stderr.String())
	}
	if want == 0 {
		if stderr.Len() != 0 || out.Len() == 0 {
			t.Fatalf("expected output on stdout only: %q %q", out.String(), stderr.String())
		}
		return out.String()
	}
	if out.Len() > 0 || stderr.Len() == 0 {
		t.Fatalf("expected diagnostic on stderr only: %q %q", out.String(), stderr.String())
	}
	return stderr.String()
}

func checkJSON(t *testing.T, db *state.Store, want string, args ...string) {
	t.Helper()
	got := invoke(t, db, 0, args...)
	var a, b any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("args %v: got %s, want %s", args, got, want)
	}
}

// Expected keys from src/noust/cli/commands/webapp.py, not the API DTOs.
func TestListAndStatus(t *testing.T) {
	db := snapshot(t, true, "")
	checkJSON(t, db, `{"items":[{"domain":"app.example.test","type":"python","status":"Unknown",
	"healthy":null,"detail":"live state unavailable in a snapshot","port":9050,"ssl_enabled":false,
	"team":"demo","project":"shop","environment":"production"}]}`,
		"--json", "ls", "--team", "DEMO", "--project=shop", "--env", "production", "--tag", " Web ")
	checkJSON(t, db, `{"items":[{"domain":"static.example.test","type":"static","status":"Static",
	"healthy":true,"detail":"served directly by the web server","port":null,"ssl_enabled":true,
	"team":"east","project":"shop","environment":"production"}]}`, "list", "--team=east", "--json")
	checkJSON(t, db, `{"items":[]}`, "list", "--tag=live", "--json", "--team=east")
	checkJSON(t, db, `{"items":[]}`, "--json", "list", "--team=missing")
	checkJSON(t, db, `{"app":{"domain":"app.example.test","type":"python","status":"running","path":"/srv/app",
	"is_static":false,"port":9050,"source":"https://***@git.example.test/shop","branch":"main",
	"deployed_at":"2026-01-03T10:00:00Z","site":{"webserver":"nginx","ssl_enabled":true,
	"config_path":"/etc/nginx/site.conf"},"service":{"name":"app.service","active":null,"enabled":null,
	"pid":null,"uptime":null},"databases":[{"engine":"postgresql","name":"shop"},{"engine":"mysql","name":"legacy"}]}}`,
		"info", "APP.EXAMPLE.TEST", "--json")
	checkJSON(t, db, `{"app":{"domain":"static.example.test","type":"static","status":"unknown","path":"/srv/static",
	"is_static":true,"port":null,"source":"https://git.example.test/static.git","branch":null,
	"deployed_at":null,"site":null,"service":null,"databases":[]}}`, "--json", "status", "--", "static.example.test")
	got := invoke(t, db, 0, "list", "--json")
	if !strings.Contains(got, `"team":"demo"`) || !strings.Contains(got, `"team":"east"`) {
		t.Fatalf("unfiltered multi-team list needs owner labels: %q", got)
	}
}

func TestSingleTeamAndUnavailableData(t *testing.T) {
	db := snapshot(t, false, "")
	for _, field := range []string{"team", "project", "environment"} {
		if strings.Contains(invoke(t, db, 0, "--json", "list"), `"`+field+`":`) {
			t.Fatalf("owner field %s should be absent", field)
		}
	}
	checkJSON(t, db, `{"teams":[{"id":1,"slug":"demo","name":"Demo","created_at":123,"created_by":null,
	"members":null,"projects":1,"resources":{"apps":1,"sites":null,"databases":null,"backup_schedules":null}}]}`,
		"--json", "team", "list")
	if !strings.Contains(invoke(t, db, 0, "status", "app.example.test", "--json"), `"databases":null`) {
		t.Fatal("missing database inventory treated as empty")
	}
}

// Derived from team.py, project.py and environment.py list_command.
func TestOwnership(t *testing.T) {
	db := snapshot(t, true, "")
	checkJSON(t, db, `{"teams":[
	{"id":1,"slug":"demo","name":"Demo","created_at":123,"created_by":null,"members":2,"projects":1,
	"resources":{"apps":1,"sites":1,"databases":2,"backup_schedules":0}},
	{"id":7,"slug":"east","name":"East","created_at":456,"created_by":"cli","members":0,"projects":1,
	"resources":{"apps":1,"sites":0,"databases":0,"backup_schedules":1}}]}`, "team", "list", "--json")
	checkJSON(t, db, `{"projects":[{"id":9,"team":"east","team_id":7,"slug":"shop","name":"East Shop",
	"created_at":123,"created_by":null,"environments":["production"],
	"resources":{"apps":1,"sites":0,"databases":0,"backup_schedules":1}}]}`, "--json", "project", "list", "--team", "East")
	checkJSON(t, db, `{"environments":[{"id":12,"team":"east","project":"shop","project_id":9,"slug":"production",
	"name":"Production","created_at":123,"created_by":null,
	"resources":{"apps":1,"sites":0,"databases":0,"backup_schedules":1}}]}`,
		"environment", "list", "--team=east", "--project=shop", "--json")
	checkJSON(t, db, `{"environments":[]}`, "--json", "environment", "list", "--project=missing")
}

func TestDeploymentPages(t *testing.T) {
	db := snapshot(t, true, "")
	for _, tc := range []struct {
		args  string
		id    int64
		total int
		next  bool
	}{
		{"--limit 1 app.example.test", 3, 2, true},
		{"app.example.test --before-id=3 --limit=1", 1, 2, false},
		{"--trigger webhook --status=success", 2, 1, false},
	} {
		args := append([]string{"history", "--json"}, strings.Fields(tc.args)...)
		var page state.DeploymentList
		got := invoke(t, db, 0, args...)
		if err := json.Unmarshal([]byte(got), &page); err != nil || len(page.Items) != 1 ||
			page.Items[0].ID != tc.id || page.Total != tc.total || (page.NextBeforeID != nil) != tc.next ||
			(tc.next && *page.NextBeforeID != tc.id) {
			t.Fatalf("unexpected page: %s", got)
		}
	}
	checkJSON(t, db, `{"items":[],"total":0,"next_before_id":null}`, "history", "--json", "gone.example.test")
}

func TestHelpAndUnsupportedCommandsWithoutStore(t *testing.T) {
	for _, cmd := range []string{"list -h", "status --help", "--json team --help", "project list --help", "environment -h", "history -h"} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) || !strings.Contains(invoke(t, nil, 0, args...), cli.Usage) {
			t.Fatalf("unexpected help handling: %s", cmd)
		}
	}
	for _, cmd := range []string{"", "--json", "web start", "app list", "deploy", "env list", "--remote PRIVATE list"} {
		args := strings.Fields(cmd)
		if cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("unexpected command claimed: %s", cmd)
		}
		invoke(t, nil, 2, args...)
	}
	for _, cmd := range []string{"list --open", "list --token=PRIVATE", "list --team", "list --team --json", "list --tag", "list --environment prod",
		"status", "status x y", "status --team hidden", "team", "team list --team a", "team create hello", "project list --project x",
		"environment delete production", "history --limit=0", "history --limit=201", "history --before-id=-1", "history --before-id abc",
		"history --status=other", "history --trigger=unknown", "history --before-id=99999999999999999999"} {
		args := strings.Fields(cmd)
		if !cli.Handles(args) || cli.NeedsSnapshot(args) {
			t.Fatalf("should reject before opening snapshot: %s", cmd)
		}
		invoke(t, nil, 2, args...)
	}
	for _, cmd := range []string{"list --tag=!", "status https://PRIVATE@x.com", "status app.example.test/path", "status a..b"} {
		args := strings.Fields(cmd)
		if cli.NeedsSnapshot(args) {
			t.Fatal("invalid input should not need a snapshot")
		}
		invoke(t, nil, 1, args...)
	}
}

type badWriter struct{}

func (badWriter) Write([]byte) (int, error) { return 0, errors.New("PRIVATE") }

func TestErrorsAndCancellation(t *testing.T) {
	db := snapshot(t, true, "")
	if s := invoke(t, db, 1, "status", "no.example.test", "--json"); !strings.Contains(s, "Application not found: no.example.test") {
		t.Fatal(s)
	}
	for _, group := range []string{"project", "environment"} {
		if s := invoke(t, db, 1, group, "list", "--team=absent"); !strings.Contains(s, "No team named 'absent'") {
			t.Fatal(s)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, stderr bytes.Buffer
	if code := cli.Run(ctx, db, []string{"list", "--json"}, &out, &stderr); code != 130 || out.Len() != 0 || stderr.String() != "Cancelled\n" {
		t.Fatalf("cancelled: %d %q %q", code, out.String(), stderr.String())
	}
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		stderr.Reset()
		if code := cli.Run(context.Background(), db, args, badWriter{}, &stderr); code != 1 || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatalf("write failure: %d %q", code, stderr.String())
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	invoke(t, db, 1, "status", "app.example.test")
}

func TestHumanOutputAndDeterminism(t *testing.T) {
	db := snapshot(t, true, "UPDATE teams SET name='East'||char(9)||'Shop'||char(10)||'A' WHERE id=7")
	for _, tc := range []struct{ cmd, want string }{
		{"--no-color list", "Total: 2 apps"}, {"list --team=nope", "No applications deployed"},
		{"status app.example.test", "live state unknown"}, {"history --limit 1", "Next page: --before-id 3"},
		{"team list", `East\tShop\nA`}, {"project list", "East Shop"}, {"environment list", "production"},
	} {
		args := strings.Fields(tc.cmd)
		if !cli.NeedsSnapshot(args) {
			t.Fatalf("valid args not recognized: %v", args)
		}
		got := invoke(t, db, 0, args...)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "Shop\nA") {
			t.Fatalf("%s: %q", tc.cmd, got)
		}
		for _, a := range [][]string{args, append([]string{"--json"}, args...)} {
			if invoke(t, db, 0, a...) != invoke(t, db, 0, a...) {
				t.Fatalf("non-deterministic output for %v", a)
			}
		}
	}
}
