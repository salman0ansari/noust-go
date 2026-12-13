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

func TestTrialCommand(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "noust.db")
	if err := os.WriteFile(path, []byte("PRIVATE fake data"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", root)
	t.Setenv("SQLITE_TMPDIR", state)

	call := func(ctx context.Context, want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := run(ctx, append([]string{"snapshot", "trial"}, args...), &out, &stderr)
		if code != want || (code == 0) != (out.Len() > 0) || (code != 0) != (stderr.Len() > 0) {
			t.Fatalf("exit=%d want=%d, output lengths %d, %d", code, want, out.Len(), stderr.Len())
		}
		both := out.String() + stderr.String()
		for _, s := range []string{"private.test", "project-x", root, "PRIVATE", "SELECT ", "INSERT ", "constraint failed"} {
			if strings.Contains(both, s) {
				t.Fatal("input, database or argument disclosure")
			}
		}
		return out.String()
	}

	for _, h := range []string{"--help", "-h", "help"} {
		if !strings.Contains(call(ctx, 0, h), "Nothing persists") {
			t.Fatal("missing command scope")
		}
	}
	args := []string{"--team", "default", "--project", "project-x", "--environment", "preview", "--domain", "private.test"}
	for _, bad := range [][]string{
		nil, {"--help", "extra"}, args[:6], append(args, "--root", path), append(args, "--token-file", path),
		append(args, "--from", path), append(args, "--type", "static"), append(args, "--install"),
		{"--domain", "private.test", "--environment", "preview", "--team", "default", "--team", "default"},
	} {
		call(ctx, 2, bad...)
	}
	for col, values := range map[int][]string{
		1: {"", "DEFAULT", " default", "--project"},
		3: {"", "-" + strings.Repeat("a", 40), "a_b", "p."},
		5: {"", "\n", " Production", "p-"},
		7: {"", "test", "a.test.", "Private.test", "a.local", "app.example.org", "127.0.0.1", "https://private.test", path, ".bad.test"},
	} {
		for _, v := range values {
			bad := append([]string(nil), args...)
			bad[col] = v
			call(ctx, 2, bad...)
		}
	}
	call(ctx, 1, "--team", "east", "--project", "project-x", "--environment", "preview", "--domain", "private.test")
	call(ctx, 1, "--team", "default", "--project", "default", "--environment", "production", "--domain", "private.test")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	call(canceled, 1, args...)

	expect := map[string]any{
		"operation": "trial", "synthetic": true, "in_memory_only": true, "persisted": false,
		"application_tables": 183.0, "schema_version": 18.0,
		"record": map[string]any{
			"team_id": 1.0, "project_id": 2.0, "production_id": 2.0, "environment_id": 3.0,
			"app_id": 1.0, "primary_id": 1.0, "additional_environment": true,
			"primary_enabled": true, "ssl_enabled": false, "deployed": false,
			"app_type": "static", "stored_status": "unknown",
		},
	}
	verify := func(receipt string) {
		t.Helper()
		var got map[string]any
		if json.Unmarshal([]byte(receipt), &got) != nil || !reflect.DeepEqual(got, expect) {
			t.Fatal("receipt or first-run sequence mismatch")
		}
	}
	staging := call(ctx, 0, args...)
	verify(staging)
	if staging != call(ctx, 0, "--domain", "private.test", "--environment", "preview", "--team", "default", "--project", "project-x") {
		t.Fatal("inconsistent reordered or repeated arguments")
	}
	expect["record"].(map[string]any)["environment_id"] = 2.0
	expect["record"].(map[string]any)["additional_environment"] = false
	args[5] = "production"
	verify(call(ctx, 0, args...))
	var stderr bytes.Buffer
	if run(ctx, append([]string{"snapshot", "trial"}, args...), shortSchemaWriter{}, &stderr) != 1 || stderr.Len() == 0 {
		t.Fatal("short write not refused")
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 1 || entries[0].Name() != "noust.db" {
		t.Fatal("unexpected disk database or sidecar")
	}
	if data, e := os.ReadFile(path); e != nil || string(data) != "PRIVATE fake data" {
		t.Fatal("unexpected input access")
	}
}
