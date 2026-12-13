// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package accesssnapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/accessgo"
)

// Writer exists only in tests, never in the library. Close the connection
// before sealing the fixture. All profiles have synthetic numeric IDs.
func sample(t *testing.T, changes string) Request {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, Filename)
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, name := range []string{"schema", "seeds", "profiles"} {
		data, err := os.ReadFile(filepath.Join("testdata", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(data)); err != nil {
			t.Fatal(err)
		}
	}
	if changes != "" {
		if _, err = db.Exec(changes); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(file, 0400); err != nil {
		t.Fatal(err)
	}
	return Request{Root: root, SHA256: digest(t, file), AccountID: 102, Kind: Application,
		TeamID: 1, ProjectID: 11, EnvironmentID: 111, AppID: 1001, Domain: "static.example.test"}
}

func digest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func checked(t *testing.T, r Request) Snapshot {
	t.Helper()
	s, err := Load(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func reject(t *testing.T, r Request) {
	t.Helper()
	s, err := Load(context.Background(), r)
	if err != ErrInvalid || s.Can(r, accessgo.AppsRead) || s.request != (Request{}) {
		t.Fatal("invalid input did not fail closed")
	}
}

func TestPinnedPythonDecisions(t *testing.T) {
	var matrix struct {
		Source      string
		Targets     []Request
		Permissions [][]accessgo.Permission
		Cases       []struct {
			AccountID int64
			Sets      []int
		}
	}
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &matrix); err != nil {
		t.Fatal(err)
	}
	if matrix.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(matrix.Targets) != 11 ||
		len(matrix.Cases) != 4 || len(accessgo.Permissions()) != 34 {
		t.Fatal("unexpected reference or incomplete matrix")
	}
	input := sample(t, "")
	for _, c := range matrix.Cases {
		if len(c.Sets) != len(matrix.Targets) {
			t.Fatal("missing reference decisions")
		}
		for i, r := range matrix.Targets {
			r.Root, r.SHA256, r.AccountID = input.Root, input.SHA256, c.AccountID
			s := checked(t, r)
			want := matrix.Permissions[c.Sets[i]]
			for _, permission := range accessgo.Permissions() {
				if s.Can(r, permission) != slices.Contains(want, permission) {
					t.Fatalf("reference mismatch at target %d for %s", i, permission)
				}
			}
			if s.Can(r, "unknown") {
				t.Fatal("unknown permission")
			}
		}
	}
	path := filepath.Join(input.Root, Filename)
	names, err := os.ReadDir(input.Root)
	if err != nil || len(names) != 1 || names[0].Name() != Filename || digest(t, path) != input.SHA256 {
		t.Fatal("changed fixture or created sidecars")
	}
}

func TestBindingAndFailure(t *testing.T) {
	r := sample(t, "")
	s := checked(t, r)
	if !s.Can(r, accessgo.AppsDeploy) || (Snapshot{}).Can(r, accessgo.AppsDeploy) {
		t.Fatal("unexpected grant")
	}
	// A successful fixture lookup for the other account proves nothing for
	// either caller unless the request matches its own snapshot exactly.
	other := r
	other.AccountID = 101
	reader := checked(t, other)
	if s.Can(other, accessgo.AppsRead) || reader.Can(r, accessgo.AppsRead) ||
		reader.Can(other, accessgo.AppsDeploy) || !reader.Can(other, accessgo.AppsRead) {
		t.Fatal("cross-account or role leakage")
	}
	for name, change := range map[string]func(*Request){
		"missing account":      func(x *Request) { x.AccountID = 900 },
		"disabled":             func(x *Request) { x.AccountID = 103 },
		"unknown kind":         func(x *Request) { x.Kind = "instance" },
		"wrong team":           func(x *Request) { x.TeamID = 2 },
		"wrong project":        func(x *Request) { x.ProjectID = 12 },
		"sibling environment":  func(x *Request) { x.EnvironmentID = 112 },
		"omitted environment":  func(x *Request) { x.EnvironmentID = 0 },
		"wrong domain":         func(x *Request) { x.Domain = "worker.example.test" },
		"not synthetic":        func(x *Request) { x.Domain = "static.example.com" },
		"malformed domain":     func(x *Request) { x.Domain = "https://static.example.test" },
		"wrong app":            func(x *Request) { x.AppID = 1002 },
		"no fallback":          func(x *Request) { x.Kind = Project },
		"no service":           func(x *Request) { x.Kind = Service },
		"service on other app": func(x *Request) { x.Kind = Service; x.ServiceID = 2002; x.ServiceName = "worker.service" },
		"hidden service field": func(x *Request) { x.ServiceID = 2002 },
		"wrong service name": func(x *Request) {
			x.Kind = Service
			x.ServiceID = 2002
			x.ServiceName = "next.service"
			x.AppID = 1002
			x.Domain = "worker.example.test"
		},
		"checksum":      func(x *Request) { x.SHA256[0] ^= 1 },
		"absent pin":    func(x *Request) { x.SHA256 = [32]byte{} },
		"relative root": func(x *Request) { x.Root = "." },
		"missing file":  func(x *Request) { x.Root = t.TempDir() },
	} {
		t.Run(name, func(t *testing.T) {
			wrong := r
			change(&wrong)
			if s.Can(wrong, accessgo.AppsDeploy) {
				t.Fatal("reused across distinct requests")
			}
			reject(t, wrong)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if bad, err := Load(ctx, r); !errors.Is(err, context.Canceled) || bad.Can(r, accessgo.AppsRead) {
		t.Fatal("cancellation was ignored")
	}
}

func TestMalformedSyntheticRows(t *testing.T) {
	// Corrupt only test fixtures, before the SQLite writer closes.
	for name, sql := range map[string]string{
		"no marker":                  "PRAGMA application_id=0",
		"legacy version":             "DELETE FROM schema_version",
		"future version":             "INSERT INTO schema_version(version) VALUES (19)",
		"invited":                    "UPDATE accounts SET status='invited' WHERE id=102",
		"untrusted generated column": "ALTER TABLE roles ADD COLUMN fake TEXT GENERATED ALWAYS AS ('x') VIRTUAL",
		"unexpected view":            "CREATE VIEW extra AS SELECT id FROM accounts",
		"locked":                     "UPDATE accounts SET status='locked',locked_until=1 WHERE id=102",
		"residual lock":              "UPDATE accounts SET locked_until=1 WHERE id=102",
		"disabled timestamp":         "UPDATE accounts SET disabled_at=1 WHERE id=102",
		"no fallback":                "DELETE FROM account_roles WHERE account_id=102",
		"unknown role":               "UPDATE account_roles SET role='removed-role' WHERE account_id=102",
		"wrong storage class":        "UPDATE account_roles SET role=cast(role AS BLOB) WHERE account_id=102",
		"broken order":               "UPDATE account_roles SET position=2 WHERE account_id=102",
		"lost seed":                  "DELETE FROM roles WHERE name='auditor'",
		"invalid edit":               "UPDATE roles SET edited=2 WHERE name='viewer'",
		"bad role JSON":              "UPDATE roles SET permissions='null' WHERE name='fixture-reader'",
		"unknown permission":         "UPDATE roles SET permissions='[\"missing\",\"self\"]' WHERE name='fixture-reader'",
		"duplicate permission":       "UPDATE roles SET permissions='[\"self\",\"self\"]' WHERE name='fixture-reader'",
		"missing scoped role":        "UPDATE access_bindings SET role='missing-role' WHERE account_id=102",
		"legacy instance binding":    "UPDATE access_bindings SET scope_kind='instance',scope_id=0 WHERE account_id=102",
		"orphan scope":               "UPDATE access_bindings SET scope_id=999 WHERE account_id=102",
		"no owner":                   "UPDATE apps SET project_id=NULL WHERE id=1001",
		"swapped environment":        "UPDATE environments SET project_id=12 WHERE id=111",
		"orphan project":             "PRAGMA foreign_keys=OFF; UPDATE projects SET team_id=999 WHERE id=11",
		"orphan app":                 "PRAGMA foreign_keys=OFF; UPDATE services SET app_id=999 WHERE id=2002",
	} {
		t.Run(name, func(t *testing.T) { reject(t, sample(t, sql)) })
	}
	// The legacy display mirror must never widen an account's real roles.
	mirror := sample(t, "UPDATE accounts SET role='operator' WHERE id=101")
	mirror.AccountID = 101
	if checked(t, mirror).Can(mirror, accessgo.AppsDeploy) {
		t.Fatal("used legacy role")
	}
}

func TestPrivateClosedFixture(t *testing.T) {
	for _, suffix := range []string{"-wal", "-journal", "-shm"} {
		r := sample(t, "")
		if err := os.WriteFile(filepath.Join(r.Root, Filename)+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
		reject(t, r)
	}
	r := sample(t, "")
	path := filepath.Join(r.Root, Filename)
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	reject(t, r)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	checked(t, r)
	if err := os.Chmod(r.Root, 0750); err != nil {
		t.Fatal(err)
	}
	reject(t, r)
	if err := os.Chmod(r.Root, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(r.Root, alias); err != nil {
		t.Fatal(err)
	}
	wrong := r
	wrong.Root = alias
	reject(t, wrong)
	original := path + ".source"
	if err := os.Rename(path, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, path); err != nil {
		t.Fatal(err)
	}
	reject(t, r)
	r = sample(t, "")
	path = filepath.Join(r.Root, Filename)
	if err := os.Link(path, path+".alias"); err != nil {
		t.Fatal(err)
	}
	reject(t, r)
}

func TestColumnContract(t *testing.T) {
	for table, column := range map[string]string{"accounts": "role", "services": "command", "apps": "env_vars", "roles": "base", "team_members": "created_by"} {
		if allowRead(sqlite3.SQLITE_READ, table, column, "main") != sqlite3.SQLITE_DENY {
			t.Fatal("unapproved column")
		}
	}
	if allowRead(sqlite3.SQLITE_READ, "accounts", "id", "temp") != sqlite3.SQLITE_DENY ||
		allowRead(sqlite3.SQLITE_UPDATE, "accounts", "id", "main") != sqlite3.SQLITE_DENY {
		t.Fatal("allowed non-main or write")
	}
}
