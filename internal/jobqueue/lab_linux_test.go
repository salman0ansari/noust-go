// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

func contents(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	check(t, err)
	return b
}

func TestCannotAdoptNoustOrSharedFiles(t *testing.T) {
	root := labPath(t)
	check(t, os.Mkdir(root, 0700))
	p := filepath.Join(root, dbName)
	// A synthetic foreign database even has the correct name, permissions
	// and a marker generated from the matching file and directory identity.
	check(t, newFile(p, 0600, ""))
	db, err := sql.Open("sqlite3", p)
	check(t, err)
	_, err = db.Exec(`CREATE TABLE schema_version(version INTEGER PRIMARY KEY);
                   INSERT INTO schema_version VALUES(18); CREATE TABLE jobs(id TEXT PRIMARY KEY);
                   INSERT INTO jobs VALUES('PRIVATE')`)
	check(t, err)
	check(t, db.Close())
	check(t, newFile(filepath.Join(root, marker), 0400, brand(root, testOwner, Limits{}.defaults())))
	orig := contents(t, p)
	if _, err := Init(bg, root, testOwner, Limits{}); err != ErrLab {
		t.Fatal("adopted existing directory")
	}
	if _, err := Open(bg, root, testOwner); err != ErrLab {
		t.Fatal("opened foreign database")
	}
	if !bytes.Equal(orig, contents(t, p)) {
		t.Fatal("touched foreign database")
	}
}

func TestStrictDirectoryAndBinding(t *testing.T) {
	for _, variant := range []string{"writable-parent", "open-root", "wide-db", "wide-marker", "symlink", "hardlink", "copy", "sidecar", "config", "wrong-binding", "foreign-trigger", "bad-row", "bad-version", "bad-app", "db-swap"} {
		t.Run(variant, func(t *testing.T) {
			q, root := start(t, Limits{1, 3})
			enqueue(t, q, 1, Update, "demo")
			db := filepath.Join(root, dbName)
			mark := filepath.Join(root, marker)
			mutations := map[string]string{
				"wrong-binding":   "UPDATE lab_identity SET binding='PRIVATE'",
				"foreign-trigger": "CREATE TRIGGER PRIVATE AFTER UPDATE ON static_jobs BEGIN SELECT RAISE(ABORT,'PRIVATE'); END",
				"bad-row":         "UPDATE static_jobs SET domain='PRIVATE.example.test'",
				"bad-version":     "PRAGMA user_version=2",
				"bad-app":         "PRAGMA application_id=0",
			}
			if stmt := mutations[variant]; stmt != "" {
				_, err := q.db.ExecContext(bg, stmt)
				check(t, err)
			}
			check(t, q.Close())
			switch variant {
			case "writable-parent":
				check(t, os.Chmod(filepath.Dir(root), 0770))
			case "open-root":
				check(t, os.Chmod(root, 0755))
			case "wide-db":
				check(t, os.Chmod(db, 0644))
			case "wide-marker":
				check(t, os.Chmod(mark, 0600))
			case "hardlink":
				check(t, os.Link(db, root+"-link"))
			case "symlink":
				check(t, os.Symlink(root, root+"-link"))
				root += "-link"
			case "sidecar":
				check(t, newFile(db+"-wal", 0600, "PRIVATE"))
			case "copy":
				check(t, os.Mkdir(root+"-copy", 0700))
				root += "-copy"
				check(t, newFile(filepath.Join(root, dbName), 0600, string(contents(t, db))))
				check(t, newFile(filepath.Join(root, marker), 0400, string(contents(t, mark))))
				db = filepath.Join(root, dbName)
			case "db-swap":
				check(t, os.Rename(db, root+"-orig"))
				check(t, newFile(db, 0600, string(contents(t, root+"-orig"))))
			case "config":
				check(t, os.Chmod(mark, 0600))
				changed := bytes.Replace(contents(t, mark), []byte("1 3 "), []byte("2 3 "), 1)
				check(t, os.WriteFile(mark, changed, 0600))
				check(t, os.Chmod(mark, 0400))
			}
			before := contents(t, db)
			if _, err := Open(bg, root, testOwner); err != ErrLab {
				t.Fatalf("expected private refusal, got %v", err)
			}
			if !bytes.Equal(before, contents(t, db)) {
				t.Fatal("refused open changed the database")
			}
		})
	}
}

func TestNoUnexpectedWritesOrRawArguments(t *testing.T) {
	root := labPath(t)
	for _, l := range []Limits{{-1, 0}, {0, -1}, {17, 1}, {1, 1001}} {
		if _, err := Init(bg, root, testOwner, l); err != ErrInvalid {
			t.Fatal("bad limit accepted")
		}
	}
	if _, err := Init(bg, root, Owner{}, Limits{}); err != ErrInvalid {
		t.Fatal("missing ownership")
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("created directory for invalid request")
	}
	q, path := start(t, Limits{})
	for _, bad := range []Request{
		{"PRIVATE", Update, "site.test", "20261213-040409-nogit"},
		{"12345678", Kind("PRIVATE"), "site.test", "20261213-040409-nogit"},
		{"12345678", Deploy, "site.com", "20261213-040409-nogit"},
		{"12345678", Update, ".test", "20261213-040409-nogit"},
		{"12345678", Deploy, "site.test", "20260229-040409-nogit"},
		{"12345678", Rollback, "site.test", "../../PRIVATE"},
		{"12345678", Update, "site.test", "20261213-040409-nogit-01"},
		{"12345678", Update, strings.Repeat("a", 64) + ".test", "20261213-040409-nogit"},
	} {
		if _, err := q.Enqueue(bg, bad); err != ErrInvalid {
			t.Fatal("invalid request admitted")
		}
	}
	for _, f := range []Filter{{Domain: "PRIVATE"}, {Status: "queued"}, {Limit: 101}, {Limit: -1}} {
		if _, err := q.List(bg, f); err != ErrInvalid {
			t.Fatal("bad filter admitted")
		}
	}
	if _, err := q.Cancel(bg, "deadbeef"); err != ErrUnknown {
		t.Fatal(err)
	}
	if _, err := q.Get(bg, "PRIVATE"); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := q.Get(bg, "deadbeef"); err != ErrUnknown {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(path, dbName), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(bg, request(2, Deploy, "app")); err != ErrLab {
		t.Fatal("did not recheck permissions")
	}
}

func TestInterruptedTransactionAndReopen(t *testing.T) {
	q, root := start(t, Limits{})
	pending := enqueue(t, q, 1, Deploy, "a")
	denyCommit := func(enable bool) {
		check(t, q.db.Raw(func(raw any) error {
			db := raw.(*sqlite3.SQLiteConn)
			if !enable {
				db.RegisterAuthorizer(nil)
				return nil
			}
			db.RegisterAuthorizer(func(op int, a, b, db string) int {
				if op == sqlite3.SQLITE_TRANSACTION && a == "COMMIT" {
					return sqlite3.SQLITE_DENY
				}
				return sqlite3.SQLITE_OK
			})
			return nil
		}))
	}
	denyCommit(true)
	if _, err := q.Enqueue(bg, request(2, Deploy, "b")); err != ErrStore {
		t.Fatal("uncommitted enqueue reported success")
	}
	if _, err := q.Claim(bg); err != ErrStore {
		t.Fatal("uncommitted claim reported success")
	}
	denyCommit(false)
	if _, err := q.Get(bg, "00000002"); err != ErrUnknown {
		t.Fatal("failed enqueue persisted")
	}
	c := claim(t, q, pending)
	denyCommit(true)
	if _, err := q.Finish(bg, c, Failed); err != ErrStore {
		t.Fatal("uncommitted finish reported success")
	}
	denyCommit(false)
	got, err := q.Get(bg, pending.ID)
	check(t, err)
	if got.Status != Running || got.FinishedAt != nil {
		t.Fatal("failed finish persisted")
	}
	check(t, q.Close())
	second, err := Open(bg, root, testOwner)
	check(t, err)
	defer second.Close()
	jobs, err := second.List(bg, Filter{})
	check(t, err)
	if len(jobs) != 1 || jobs[0].Status != Failed || !jobs[0].Interrupted || jobs[0].ID != pending.ID {
		t.Fatal("wrong interrupted recovery")
	}
}

func TestContextCancellationBeforeCommit(t *testing.T) {
	q, _ := start(t, Limits{})
	j := enqueue(t, q, 1, Deploy, "a")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	// Interrupt the request after the SQL UPDATE, before the commit.
	_, err := transact(ctx, q, func(tx *sql.Tx) (Job, error) {
		modified, err := q.change(ctx, tx, j.ID, Pending, "status='running', started=created")
		cancel()
		return modified, err
	})
	if err != context.Canceled {
		t.Fatal(err)
	}
	stable, err := q.Get(bg, j.ID)
	check(t, err)
	if !reflect.DeepEqual(stable, j) {
		t.Fatal("cancelled request advanced job")
	}
	if _, err := q.Cancel(ctx, j.ID); err != context.Canceled {
		t.Fatal(err)
	}
	// Waits for the one writer respect deadlines, too.
	q.gate <- struct{}{}
	blocked, stop := context.WithTimeout(bg, 10*time.Millisecond)
	defer stop()
	_, err = q.Claim(blocked)
	<-q.gate
	if err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	claim(t, q, j)
}

func TestRecoveryTransactionCanRetry(t *testing.T) {
	q, root := start(t, Limits{})
	a := enqueue(t, q, 1, Update, "a")
	claim(t, q, a)
	enqueue(t, q, 2, Deploy, "b")
	original, err := q.List(bg, Filter{})
	check(t, err)
	check(t, q.db.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, db string) int {
			if op == sqlite3.SQLITE_TRANSACTION && a == "COMMIT" {
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	if err := q.recover(bg); err != ErrStore {
		t.Fatal("interrupted recovery reported success")
	}
	check(t, q.db.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil)
		return nil
	}))
	unchanged, err := q.List(bg, Filter{})
	check(t, err)
	if !reflect.DeepEqual(unchanged, original) {
		t.Fatal("partial recovery")
	}
	check(t, q.Close())
	reopened, err := Open(bg, root, testOwner)
	check(t, err)
	defer reopened.Close()
	got, err := reopened.List(bg, Filter{Status: Failed})
	check(t, err)
	if len(got) != 2 || !got[0].Interrupted || !got[1].Interrupted {
		t.Fatal("orphan recovery did not retry")
	}
}

func TestRecordBoundNeverPrunes(t *testing.T) {
	q, _ := start(t, Limits{})
	// Fill the lab with inert terminal fixtures in one transaction.
	_, err := q.db.ExecContext(bg, `WITH RECURSIVE ids(i) AS (
         VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<?)
         INSERT INTO static_jobs(id,kind,domain,release_id,status,created,finished)
         SELECT printf('%08x',i),'deploy','demo.test','20260101-000000-nogit','cancelled',i,i FROM ids`, MaxRecords)
	check(t, err)
	if _, err := q.Enqueue(bg, request(MaxRecords+1, Update, "a")); err != ErrFull {
		t.Fatal("unbounded retention")
	}
	first, err := q.Get(bg, "00000001")
	check(t, err)
	if first.Status != Cancelled {
		t.Fatal("oldest terminal record changed")
	}
	page, err := q.List(bg, Filter{})
	check(t, err)
	if len(page) != 50 || page[0].ID != "00001000" {
		t.Fatal("wrong page order or size")
	}
}

func TestConcurrentManagerOpen(t *testing.T) {
	q, root := start(t, Limits{})
	enqueue(t, q, 1, Deploy, "a")
	check(t, q.Close())
	const n = 8
	var handles [n]*Queue
	var errs [n]error
	raceN(n, func(i int) { handles[i], errs[i] = Open(bg, root, testOwner) })
	successes := 0
	for i, err := range errs {
		if err == nil {
			successes++
			check(t, handles[i].Close())
			continue
		}
		if err != ErrLocked {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("got %d managers", successes)
	}
}
