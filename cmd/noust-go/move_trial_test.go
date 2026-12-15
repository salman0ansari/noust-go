// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build cgo

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSnapshotMoveTrialCommand(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "noust.db")
	if err := os.WriteFile(path, []byte("PRIVATE inert marker"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", root)
	t.Setenv("SQLITE_TMPDIR", state)
	call := func(ctx context.Context, want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := run(ctx, append([]string{"snapshot", "move-trial"}, args...), &out, &stderr)
		if code != want || (want == 0) != (out.Len() > 0) || (want != 0) != (stderr.Len() > 0) {
			t.Fatalf("exit=%d want=%d, output lengths %d, %d", code, want, out.Len(), stderr.Len())
		}
		for _, s := range []string{root, "PRIVATE", "secret.example.test", "wrong-team", "UPDATE ", "sqlite3", "constraint failed"} {
			if strings.Contains(out.String()+stderr.String(), s) {
				t.Fatal("unexpected input or database detail in output")
			}
		}
		return out.String()
	}
	for _, help := range []string{"-h", "--help", "help"} {
		if !strings.Contains(call(ctx, 0, help), "Nothing persists") {
			t.Fatal("missing boundary in help text")
		}
	}
	args := []string{"shop.example.test", "--team", "default", "--project", "shop", "--env", "production"}
	for _, malformed := range [][]string{
		nil, {"--help", "PRIVATE"}, args[:5], args[1:], append(args, "--json"), append(args, "--from", path),
		append(args, "--root", root), append(args, "--apply"), append(args, "--account", "PRIVATE"),
		{args[0], "--team", "default", "--team", "default", "--env", "production"},
		{args[0], "--team", "default", "--project", "shop", "--environment", "production"},
	} {
		call(ctx, 2, malformed...)
	}
	for pos, values := range map[int][]string{
		0: {"", "Shop.example.test", "*.test", "https://example.test", path, "example.org", "127.0.0.1"},
		2: {"", "default ", "Default", "\n", "é", "--team"},
		4: {"", "a_b", "-a", "default.", strings.Repeat("p", 41)},
		6: {"", " production", "Production", "p-", "p:1"},
	} {
		for _, value := range values {
			bad := append([]string(nil), args...)
			bad[pos] = value
			call(ctx, 2, bad...)
		}
	}
	for pos, values := range map[int][]string{
		0: {"secret.example.test", "preview.example.test"},
		2: {"wrong-team"}, 4: {"missing"}, 6: {"staging", "testing"},
	} {
		for _, value := range values {
			bad := append([]string(nil), args...)
			bad[pos] = value
			call(ctx, 1, bad...)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	call(canceled, 1, args...)
	rows := map[string]any{"apps": 2.0, "sites": 2.0, "databases": 2.0, "backup_schedules": 2.0}
	for project, id := range map[string]float64{"shop": 2, "default": 1} {
		args[4] = project
		raw := call(ctx, 0, args...)
		if raw != call(ctx, 0, args[0], "--env", "production", "--team", "default", "--project", project) {
			t.Fatal("reordered flags changed trial")
		}
		want := map[string]any{
			"operation": "move-trial", "synthetic": true, "in_memory_only": true, "persisted": false,
			"schema_version": 18.0, "application_tables": 183.0,
			"record": map[string]any{
				"from":  map[string]any{"team_id": 1.0, "project_id": 2.0, "environment_id": 3.0},
				"to":    map[string]any{"team_id": 1.0, "project_id": id, "environment_id": id},
				"moved": rows, "undone": rows, "restored": true,
			},
		}
		var got map[string]any
		if json.Unmarshal([]byte(raw), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("unexpected fields, destination or follower counts")
		}
	}
	var stderr bytes.Buffer
	if run(ctx, append([]string{"snapshot", "move-trial"}, args...), shortSchemaWriter{}, &stderr) != 1 || stderr.Len() == 0 {
		t.Fatal("short write accepted")
	}
	data, err := os.ReadFile(path)
	entries, e := os.ReadDir(state)
	if err != nil || string(data) != "PRIVATE inert marker" || e != nil || len(entries) != 1 {
		t.Fatal("unexpected file change or sidecar")
	}
}
