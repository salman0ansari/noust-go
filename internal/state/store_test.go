// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Only the test setup ever uses a write-capable connection. End the fixture
// transaction and close that connection before handing the file to Open.
func testSnapshot(t *testing.T, modify func(*sql.DB)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	ddl, err := os.ReadFile("testdata/snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if modify != nil {
		modify(db)
	}
	return path
}

func openSnapshot(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func fileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func TestImmutableSnapshot(t *testing.T) {
	path := testSnapshot(t, nil)
	// Reserved URI characters are just filename bytes, not SQLite options.
	name := filepath.Join(filepath.Dir(path), "private ?mode=rwc&cache=shared#%23.db")
	if err := os.Rename(path, name); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, name)
	s := openSnapshot(t, name)
	if SQLiteVersion() == "" {
		t.Fatal("no SQLite version")
	}
	if _, err := s.db.Exec("CREATE TABLE unexpected (id INTEGER)"); err == nil {
		t.Fatal("read-only handle accepted DDL")
	}
	if _, err := s.ListApps(context.Background(), AppFilter{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetApp(context.Background(), "app.example.test"); !errors.Is(err, ErrRead) {
		t.Fatalf("closed store error = %v", err)
	}
	if after := fileDigest(t, name); before != after {
		t.Fatal("file modified")
	}
	fi, err := os.Stat(name)
	if err != nil || fi.Mode().Perm() != 0400 {
		t.Fatal("permissions changed")
	}
	entries, err := os.ReadDir(filepath.Dir(name))
	if err != nil || len(entries) != 1 {
		t.Fatal("unexpected sidecar files")
	}
}

func TestRejectUnsafeSnapshots(t *testing.T) {
	root := t.TempDir()
	path := testSnapshot(t, nil)
	link := filepath.Join(root, "shortcut")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Dir(path), dirLink); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, "empty.db")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing.db")
	for _, candidate := range []string{"", "state.db", root, link, filepath.Join(dirLink, "state.db"), empty, missing} {
		if _, err := Open(candidate); !errors.Is(err, ErrSnapshot) {
			t.Errorf("unsafe path error = %v", err)
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing DB")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("world-readable snapshot: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0644 {
		t.Fatal("modified permissions")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		path := testSnapshot(t, nil)
		if err := os.WriteFile(path+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); !errors.Is(err, ErrSnapshot) {
			t.Errorf("%s not rejected: %v", suffix, err)
		}
	}
}

func TestRejectIncompatibleSchemaWithoutMigration(t *testing.T) {
	for label, edit := range map[string]string{
		"newer":          "INSERT INTO schema_version VALUES(19)",
		"older":          "DELETE FROM schema_version WHERE version=18",
		"empty ledger":   "DELETE FROM schema_version",
		"missing ledger": "DROP TABLE schema_version; PRAGMA user_version=18",
		"missing column": "ALTER TABLE apps DROP COLUMN keep_releases",
		"missing table":  "DROP TABLE services",
		"view":           "ALTER TABLE services RENAME TO actual_services; CREATE VIEW services AS SELECT * FROM actual_services",
	} {
		t.Run(label, func(t *testing.T) {
			path := testSnapshot(t, func(db *sql.DB) {
				if _, err := db.Exec(edit); err != nil {
					t.Fatal(err)
				}
			})
			before := fileDigest(t, path)
			if _, err := Open(path); !errors.Is(err, ErrSchema) {
				t.Fatalf("error = %v", err)
			}
			if fileDigest(t, path) != before {
				t.Fatal("modified incompatible database")
			}
		})
	}
	corrupt := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(corrupt, []byte("not a database"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(corrupt); err == nil {
		t.Fatal("corrupt snapshot accepted")
	}
}

func TestContextCancellationAndConcurrentReaders(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.ListApps(ctx, AppFilter{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.GetApp(ctx, "app.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.ListDeployments(ctx, DeploymentFilter{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.GetDeployment(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.ListRecentDeployments(ctx, "app.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	held, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	_, err = s.ListApps(short, AppFilter{})
	if closeErr := held.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for connection: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app, err := s.GetApp(ctx, "APP.example.TEST")
			if err != nil || len(app.Tags) != 2 {
				t.Errorf("concurrent app: %v", err)
				return
			}
			app.Tags[0] = "mutated"
			history, err := s.ListDeployments(ctx, DeploymentFilter{Domain: app.Domain})
			if err != nil || len(history.Items) != 2 {
				t.Errorf("concurrent history: %v", err)
			}
		}()
	}
	wg.Wait()
	app, err := s.GetApp(ctx, "app.example.test")
	if err != nil || !reflect.DeepEqual(app.Tags, []string{"live", "web"}) {
		t.Fatal("shared mutable state")
	}
}

func TestPrivateFieldsAndErrorRedaction(t *testing.T) {
	// Random at runtime to exercise non-logging without storing credentials.
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	marker := hex.EncodeToString(nonce[:])
	path := testSnapshot(t, func(db *sql.DB) {
		for _, q := range []string{
			`UPDATE apps SET env_vars=?1, webhook_secret=?1, source='https://'||?1||'@git.example.test/app.git?q='||?1||'#'||?1,health_path='/ready?q='||?1`,
			`UPDATE services SET command=?1, environment=?1`,
			`UPDATE deployments SET error=?1,log_path=?1,hooks=?1,certificate_output=?1,warnings=?1,commit_message=?1,snapshot_backup=?1,cancelled_by=?1`,
		} {
			if _, err := db.Exec(q, marker); err != nil {
				t.Fatal(err)
			}
		}
	})
	s := openSnapshot(t, path)
	ctx := context.Background()
	apps, err := s.ListApps(ctx, AppFilter{})
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.ListDeployments(ctx, DeploymentFilter{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]any{apps, history})
	if err != nil || strings.Contains(string(data), marker) {
		t.Fatal("private field or invalid JSON")
	}
	for _, app := range apps.Apps {
		if !app.WebhookEnabled || app.Source == nil || *app.Source != "https://***@git.example.test/app.git" || app.HealthPath == nil || *app.HealthPath != "/ready" {
			t.Fatal("unexpected redaction")
		}
	}
	if !history.Items[0].HasLog {
		t.Fatal("lost log presence flag")
	}
	bad := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec("UPDATE apps SET port=?", marker); err != nil {
			t.Fatal(err)
		}
	}))
	if _, err := bad.ListApps(ctx, AppFilter{}); !errors.Is(err, ErrRead) || strings.Contains(err.Error(), marker) {
		t.Fatal("unsanitized scan failure")
	}
}
