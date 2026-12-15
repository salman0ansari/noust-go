// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Build only from checked-in synthetic data, never from a user's snapshot.
func serviceExample(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "private")
	t.Setenv("NOUST_DATA_DIR", root)
	if err := os.MkdirAll(filepath.Join(root, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "state", "noust.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range []string{"snapshot.sql", "service_inventory.sql"} {
		script, err := os.ReadFile(filepath.Join("../../internal/state/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestServiceCLIReadOnly(t *testing.T) {
	root, path := serviceExample(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type record struct {
		name, status string
		enabled      bool
	}
	cases := map[string][]record{
		"app.example.test": {
			{"api@blue", "active", true},
			{"worker-v2.service", "failed", false},
			{"Batch_1", "inactive", true},
			{"api@green", "active", false},
		},
		"static.example.test": {},
		"other.example.test":  {{"other-app", "active", true}},
	}
	checks := 0
	for app, rows := range cases {
		for _, status := range []string{"", "active", "inactive", "failed"} {
			for _, enabled := range []string{"", "yes", "no"} {
				args := []string{"service", "list", "--app", strings.ToUpper(app), "--snapshot"}
				if status != "" {
					args = append(args, "--status="+status)
				}
				if enabled != "" {
					args = append(args, "--enabled", enabled)
				}
				items := []any{}
				for _, r := range rows {
					if (status == "" || status == r.status) && (enabled == "" || (enabled == "yes") == r.enabled) {
						items = append(items, map[string]any{"name": r.name, "status": r.status, "enabled": r.enabled})
					}
				}
				want := map[string]any{"snapshot": true, "app": app, "items": items}
				for _, argv := range [][]string{append([]string{"--json"}, args...), append(args, "--json")} {
					var out, stderr bytes.Buffer
					var got any
					if run(context.Background(), argv, &out, &stderr) != 0 || stderr.Len() != 0 ||
						json.Unmarshal(out.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("unexpected report for %v: %s %s", argv, out.String(), stderr.String())
					}
					checks++
				}
			}
		}
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("snapshot changed")
	}
	for _, dir := range []string{root, filepath.Dir(path)} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Fatal("created a sidecar or other file")
		}
	}
	t.Logf("%d exact reports on unchanged, synthetic 0400 inventory", checks)
}

func TestServiceCLIPrivateBoundaries(t *testing.T) {
	root, path := serviceExample(t)
	args := strings.Fields("--no-color --json service list --app app.example.test --snapshot")
	refuse := func() {
		t.Helper()
		var out, stderr bytes.Buffer
		if run(context.Background(), args, &out, &stderr) != 1 || out.Len() != 0 ||
			stderr.Len() == 0 || strings.Contains(stderr.String(), root) || strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatalf("expected sanitized, fail-closed refusal: %q %q", out.String(), stderr.String())
		}
	}
	for _, invalid := range []string{"", "/", "PRIVATE", root + "/.", root + "/"} {
		t.Setenv("NOUST_DATA_DIR", invalid)
		refuse()
	}
	t.Setenv("NOUST_DATA_DIR", root)
	for _, tc := range []struct {
		file      string
		bad, good os.FileMode
	}{
		{path, 0644, 0600}, {filepath.Dir(path), 0755, 0700}, {root, 0711, 0700},
	} {
		if err := os.Chmod(tc.file, tc.bad); err != nil {
			t.Fatal(err)
		}
		refuse()
		if err := os.Chmod(tc.file, tc.good); err != nil {
			t.Fatal(err)
		}
	}
	var out, stderr bytes.Buffer
	if run(context.Background(), args, &out, &stderr) != 0 {
		t.Fatal("valid private 0600 copy refused")
	}
	alias := root + "-alias"
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", alias)
	refuse()
	t.Setenv("NOUST_DATA_DIR", root)
	if err := os.Link(path, path+".other"); err != nil {
		t.Fatal(err)
	}
	refuse()
	_, path = serviceExample(t)
	if err := os.WriteFile(path+"-wal", []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	refuse()
}
