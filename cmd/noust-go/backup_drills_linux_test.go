// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupDrillsPrivateSnapshot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	dir := filepath.Join(root, "state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", root)
	path := filepath.Join(dir, "noust.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"snapshot.sql", "drills.sql"} {
		script, err := os.ReadFile(filepath.Join("../../internal/state/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	call := func(raw string, want int) string {
		t.Helper()
		var out, diag bytes.Buffer
		code := run(context.Background(), strings.Fields(raw), &out, &diag)
		if code != want || (want != 0 && (out.Len() != 0 || diag.Len() == 0)) ||
			(want == 0 && (out.Len() == 0 || diag.Len() != 0)) ||
			strings.Contains(out.String()+diag.String(), root) || strings.Contains(out.String()+diag.String(), "PRIVATE") {
			t.Fatalf("unexpected result %s: exit %d", raw, code)
		}
		return out.String()
	}
	variants := []string{"backup drills app.example.test --limit=1 --json", "--json backup drills app.example.test --limit 1"}
	first := call(variants[0], 0)
	if !json.Valid([]byte(first)) || call(variants[1], 0) != first || !strings.Contains(first, `"last_ok_id":4`) {
		t.Fatal("failed to read a private snapshot consistently")
	}
	after, err := os.ReadFile(path)
	got, statErr := os.Stat(path)
	if err != nil || statErr != nil || !bytes.Equal(before, after) || !os.SameFile(st, got) || got.Mode() != 0400 || !st.ModTime().Equal(got.ModTime()) {
		t.Fatal("snapshot changed")
	}
	for _, d := range []string{root, dir} {
		if entries, err := os.ReadDir(d); err != nil || len(entries) != 1 {
			t.Fatal("created a sidecar or other file")
		}
	}
	refuse := func() {
		for _, raw := range variants {
			call(raw, 1)
		}
	}
	for _, d := range []string{root, dir} {
		if err := os.Chmod(d, 0750); err != nil {
			t.Fatal(err)
		}
		refuse()
		if err := os.Chmod(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(filepath.Dir(root), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", alias)
	refuse()
	t.Setenv("NOUST_DATA_DIR", root)
	if err := os.Link(path, filepath.Join(root, "another-copy")); err != nil {
		t.Fatal(err)
	}
	refuse()
	call("backup drills", 2)
	call("backup drill app.example.test", 2)
	call("backup drills app.example.test --run", 2)
	call("backup drills --help", 0)
	call("backup --help", 0)
}
