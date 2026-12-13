// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/state"
)

type sample struct{ source, root, pin, working string }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func bytesOf(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func sum(t *testing.T, path string) string { return fmt.Sprintf("%x", sha256.Sum256(bytesOf(t, path))) }

func fixture(t *testing.T, extra string) sample {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("ordinary user required")
	}
	p := t.TempDir()
	must(t, os.Chmod(p, 0700))
	src := filepath.Join(p, "snapshot.db")
	must(t, os.WriteFile(src, nil, 0600))
	db, err := sql.Open("sqlite3", src)
	must(t, err)
	defer db.Close()
	ddl := string(bytesOf(t, "../state/testdata/snapshot.sql"))
	ddl = strings.Replace(ddl, "tag TEXT, PRIMARY KEY", "tag TEXT CHECK (tag!='reject'), PRIMARY KEY", 1)
	_, err = db.Exec(ddl + `
	ALTER TABLE app_tags ADD COLUMN created_at TEXT;
	UPDATE teams SET created_by='PRIVATE';
	UPDATE apps SET env_vars='PRIVATE';` + extra)
	must(t, err)
	must(t, db.Close())
	r := filepath.Join(p, "owned copy")
	return sample{src, r, sum(t, src), filepath.Join(r, "state", "noust.db")}
}

func (s sample) invoke(t *testing.T, expect int, args ...string) report {
	t.Helper()
	var out, stderr bytes.Buffer
	all := append([]string{args[0], "--root", s.root}, args[1:]...)
	got := Run(context.Background(), all, &out, &stderr)
	if sum(t, s.source) != s.pin {
		t.Fatal("input changed")
	}
	if got != expect || strings.Contains(out.String()+stderr.String(), "PRIVATE") ||
		(got != 0 && (out.Len() != 0 || stderr.Len() == 0)) || (got == 0 && stderr.Len() != 0) {
		t.Fatalf("wanted %d, exit %d: %s %s", expect, got, out.String(), stderr.String())
	}
	var result report
	if expect == 0 {
		must(t, json.Unmarshal(out.Bytes(), &result))
		if result.Operation != args[0] || result.SHA != sum(t, s.working) || result.Original != s.pin ||
			!slices.Contains(result.Backups, s.pin) || !slices.Contains(result.Backups, result.SHA) {
			t.Fatalf("inconsistent result %#v", result)
		}
	}
	return result
}

func (s sample) init(t *testing.T, code int) report {
	t.Helper()
	return s.invoke(t, code, "init", "--from", s.source, "--sha256", s.pin)
}

func TestWorkspaceRehearsal(t *testing.T) {
	s := fixture(t, "")
	t.Setenv("NOUST_DATA_DIR", "/never-use-this")
	first := s.init(t, 0)
	s.init(t, 1) // cannot adopt or replace an existing path
	if first.SHA != s.pin || len(first.Backups) != 1 || first.Previous != "" {
		t.Fatal(first)
	}
	current := s.pin
	for _, change := range []string{
		"app tag add APP.example.TEST blue Prod blue",
		"app tag remove app.example.test blue",
		"app tag set app.example.test",
		"team rename demo Frontend",
		"project rename shop Sale --team demo",
		"environment rename production Shows --project shop --team demo",
	} {
		r := s.invoke(t, 0, append([]string{"edit", "--expect", current, "--"}, strings.Fields(change)...)...)
		if r.Previous != current || r.SHA == current || r.Result == nil {
			t.Fatal(r)
		}
		current = r.SHA
		if !only(filepath.Dir(s.working), "noust.db") || !only(s.root, marker, "state", "backups") {
			t.Fatal("sidecar or unexpected entry")
		}
	}
	last := s.invoke(t, 0, "status")
	if len(last.Backups) != 7 {
		t.Fatal(last)
	}
	active, err := state.Open(s.working)
	must(t, err)
	app, err := active.GetApp(context.Background(), "app.example.test")
	must(t, err)
	must(t, active.Close())
	if len(app.Tags) != 0 {
		t.Fatal("tags did not clear")
	}
	backupNames, err := entries(filepath.Join(s.root, "backups"), maxBackups)
	must(t, err)
	activeInfo, err := privateFile(s.working, 0400)
	must(t, err)
	for _, name := range backupNames {
		path := filepath.Join(s.root, "backups", name)
		fi, err := privateFile(path, 0400)
		must(t, err)
		if os.SameFile(fi, activeInfo) || !strings.HasPrefix(name, sum(t, path)+".") {
			t.Fatal("backup identity")
		}
	}
	s.invoke(t, 1, "edit", "--expect", s.pin, "--", "team", "rename", "demo", "Changed")
	s.invoke(t, 1, "rollback", "--expect", current, "--to", strings.Repeat("0", 64))
	s.invoke(t, 1, "rollback", "--expect", current, "--to", current)
	s.invoke(t, 1, "edit", "--expect", current, "--", "team", "rename", "absent", "PRIVATE")
	if sum(t, s.working) != current {
		t.Fatal("failed change published")
	}
	back := s.invoke(t, 0, "rollback", "--expect", current, "--to", s.pin)
	if back.SHA != s.pin || back.Previous != current || !bytes.Equal(bytesOf(t, s.source), bytesOf(t, s.working)) {
		t.Fatal("not a byte-equivalent original")
	}
	s.invoke(t, 0, "rollback", "--expect", s.pin, "--to", current)
}

func TestWorkspaceRejectsUnsafeInputs(t *testing.T) {
	for _, mode := range []string{"permissions", "directory", "symlink", "parent link", "linked", "wal", "shm", "journal", "pin", "existing", "wrong name", "root link"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t, "")
			from, pin := s.source, s.pin
			switch mode {
			case "permissions":
				must(t, os.Chmod(from, 0644))
			case "directory":
				must(t, os.Chmod(filepath.Dir(from), 0755))
			case "symlink":
				must(t, os.Rename(from, from+".copy"))
				must(t, os.Symlink(from+".copy", from))
			case "parent link":
				link := filepath.Join(filepath.Dir(from), "linked")
				must(t, os.Symlink(filepath.Dir(from), link))
				from = filepath.Join(link, "snapshot.db")
			case "linked":
				must(t, os.Link(from, from+".linked"))
			case "wal", "shm", "journal":
				must(t, os.WriteFile(from+"-"+mode, []byte{1}, 0600))
			case "pin":
				pin = strings.Repeat("a", 64)
			case "existing":
				must(t, os.Mkdir(s.root, 0700))
			case "wrong name":
				s.invoke(t, 2, "init", "--from", filepath.Join(filepath.Dir(from), "noust.db"), "--sha256", pin)
				return
			case "root link":
				must(t, os.Symlink(filepath.Dir(from), s.root))
			}
			s.invoke(t, 1, "init", "--from", from, "--sha256", pin)
			if mode != "existing" && mode != "root link" {
				if _, err := os.Lstat(s.root); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed init left a workspace: %v", err)
				}
			}
		})
	}
}

func TestWorkspaceSchemaAndAtomicFailure(t *testing.T) {
	for _, q := range []string{
		"DELETE FROM schema_version WHERE version=18;",
		"INSERT INTO schema_version VALUES (19);",
		"ALTER TABLE app_tags RENAME COLUMN created_at TO start;",
		"ALTER TABLE app_tags ADD COLUMN unknown TEXT;",
		"CREATE TRIGGER tags_view AFTER INSERT ON app_tags BEGIN SELECT 1; END;",
		"ALTER TABLE projects ADD COLUMN short TEXT GENERATED ALWAYS AS (substr(name,1,2));",
	} {
		s := fixture(t, q)
		s.init(t, 1)
		if _, err := os.Stat(s.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid snapshot was published")
		}
	}
	// Exercise a genuine database constraint error after DELETE and one
	// successful INSERT. The candidate is discarded, never a partial set.
	s := fixture(t, "")
	s.init(t, 0)
	s.invoke(t, 1, "edit", "--expect", s.pin, "--", "app", "tag", "set", "app.example.test", "first", "reject")
	r := s.invoke(t, 0, "status")
	if r.SHA != s.pin || len(r.Backups) != 1 {
		t.Fatal("failed batch leaked")
	}
}

func TestWorkspaceIntegrity(t *testing.T) {
	for _, mode := range []string{"perms", "foreign", "backup link", "backup bytes", "marker", "active bytes", "active link", "extra", "sidecar", "mode"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture(t, "")
			s.init(t, 0)
			dir := filepath.Join(s.root, "backups")
			names, err := entries(dir, maxBackups)
			must(t, err)
			file := filepath.Join(dir, names[0])
			switch mode {
			case "perms":
				must(t, os.Chmod(file, 0600))
			case "foreign":
				other := fixture(t, "")
				other.init(t, 0)
				otherDir := filepath.Join(other.root, "backups")
				files, err := entries(otherDir, maxBackups)
				must(t, err)
				must(t, os.Rename(filepath.Join(otherDir, files[0]), file))
			case "backup link":
				must(t, os.Link(file, filepath.Join(filepath.Dir(s.root), "copy")))
			case "backup bytes", "active bytes", "marker":
				if mode == "active bytes" {
					file = s.working
				}
				if mode == "marker" {
					file = filepath.Join(s.root, marker)
				}
				must(t, os.Chmod(file, 0600))
				must(t, os.WriteFile(file, []byte("different bytes"), 0600))
				must(t, os.Chmod(file, 0400))
			case "active link":
				must(t, os.Remove(s.working))
				must(t, os.Symlink(s.source, s.working))
			case "extra":
				must(t, os.WriteFile(filepath.Join(s.root, "extra"), nil, 0600))
			case "sidecar":
				must(t, os.WriteFile(s.working+"-wal", nil, 0600))
			case "mode":
				must(t, os.Chmod(s.root, 0755))
			}
			s.invoke(t, 1, "status")
			s.invoke(t, 1, "edit", "--expect", s.pin, "--", "team", "rename", "demo", "Ignore")
		})
	}
}

func TestWorkspaceLockAndCancel(t *testing.T) {
	s := fixture(t, "")
	s.init(t, 0)
	dir, err := locked(s.root)
	must(t, err)
	s.invoke(t, 1, "edit", "--expect", s.pin, "--", "team", "rename", "demo", "Waiting")
	s.invoke(t, 1, "status")
	must(t, dir.Close())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := execute(ctx, request{op: "status", root: s.root}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if result := s.invoke(t, 0, "status"); result.SHA != s.pin {
		t.Fatal(result)
	}
}

func TestWorkspaceGrammarAndAuthorizer(t *testing.T) {
	base := []string{"edit", "--root", "/private/ws", "--expect", strings.Repeat("b", 64)}
	for _, args := range [][]string{
		{"status", "--root", "."}, {"not-a-command", "--root", "/private/ws"},
		{"status", "--root", "/private/ws", "--extra"}, {"status", "--root", "/private/ws", "--root", "/private/ws"},
		{"rollback", "--root", "/private/ws", "--expect", "bad", "--to", "bad"},
		{"status", "--root", "/private/ws", "--", "ignored"}, base,
		append(slices.Clone(base), "--", "team", "delete", "fail"),
		append(slices.Clone(base), "--", "app", "tag", "deploy", "prod"),
	} {
		if code := Run(context.Background(), args, io.Discard, io.Discard); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
	if Run(context.Background(), []string{"--help"}, io.Discard, io.Discard) != 0 {
		t.Error("help")
	}
	for _, tc := range []struct {
		op         int
		table, col string
	}{
		{sqlite3.SQLITE_UPDATE, "teams", "slug"}, {sqlite3.SQLITE_UPDATE, "apps", "name"}, {sqlite3.SQLITE_READ, "apps", "env_vars"},
		{sqlite3.SQLITE_INSERT, "services", ""}, {sqlite3.SQLITE_DELETE, "teams", ""}, {sqlite3.SQLITE_PRAGMA, "user_version", ""},
	} {
		if authorize(tc.op, tc.table, tc.col, "main") != sqlite3.SQLITE_DENY {
			t.Fatal(tc)
		}
	}
	if authorize(sqlite3.SQLITE_READ, "apps", "domain", "other") != sqlite3.SQLITE_DENY {
		t.Fatal("foreign table allowed")
	}
}

func TestWorkspaceQuotaStillAllowsRollback(t *testing.T) {
	s := fixture(t, "")
	r := s.init(t, 0)
	for i := 1; i < maxBackups; i++ {
		r = s.invoke(t, 0, "edit", "--expect", r.SHA, "--", "team", "rename", "demo", fmt.Sprintf("Name%d", i))
	}
	if len(r.Backups) != maxBackups {
		t.Fatal(r)
	}
	s.invoke(t, 1, "edit", "--expect", r.SHA, "--", "team", "rename", "demo", "One more")
	r = s.invoke(t, 0, "rollback", "--expect", r.SHA, "--to", s.pin)
	if r.SHA != s.pin || len(r.Backups) != maxBackups {
		t.Fatal(r)
	}
}
