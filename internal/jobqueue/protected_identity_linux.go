// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const (
	protectedFormat      = "NJQ3"
	protectedProfile     = "identity-only"
	protectedVersion     = 3
	protectedApplication = 0x4e4a5133
	protectedPolicyDDL   = `CREATE TABLE protected_policy (
		id INTEGER PRIMARY KEY CHECK(id=1),
		revision INTEGER NOT NULL CHECK(revision=1),
		frozen INTEGER NOT NULL CHECK(frozen=0)
	) STRICT`
)

// ProtectedIdentityLease holds an inert v3 identity lock. It exposes neither
// a mutable Queue nor a database handle, and has no dispatcher or jobs.
type ProtectedIdentityLease struct {
	dir  *os.File
	pair PairIdentity
	tag  string
}

func (l *ProtectedIdentityLease) Identity() (PairIdentity, string) { return l.pair, l.tag }
func (l *ProtectedIdentityLease) Close() error                     { return l.dir.Close() }

func InitProtectedIdentity(ctx context.Context, root string, owner Owner, p PairIdentity) (*ProtectedIdentityLease, error) {
	if !p.valid() {
		return nil, ErrInvalid
	}
	return protectedIdentity(ctx, root, owner, p.Domain, &p)
}

func OpenProtectedIdentity(ctx context.Context, root string, owner Owner, domain string) (*ProtectedIdentityLease, error) {
	return protectedIdentity(ctx, root, owner, domain, nil)
}

func protectedChild(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

func protectedBinding(dir *os.File, owner Owner) string {
	root, err := dir.Stat()
	db, ok := regular(protectedChild(dir, dbName), 0600)
	if err != nil || !ok {
		return ""
	}
	d, f := root.Sys().(*syscall.Stat_t), db.Sys().(*syscall.Stat_t)
	if d.Dev != f.Dev {
		return ""
	}
	raw := fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d", d.Uid, d.Dev, d.Ino, f.Dev, f.Ino, owner.ProjectID, owner.EnvironmentID)
	return fmt.Sprintf("%s %s 1 1 %x\n", protectedFormat, protectedProfile, sha256.Sum256([]byte(raw)))
}

func protectedPinned(dir *os.File, root, binding string, owner Owner) bool {
	if !private(root) || binding == "" || protectedBinding(dir, owner) != binding {
		return false
	}
	parent, err := protectedpath.OpenParent(root)
	if err != nil {
		return false
	}
	defer parent.Close()
	other, err := os.OpenFile(protectedChild(parent, filepath.Base(root)), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer other.Close()
	a, e1 := dir.Stat()
	b, e2 := other.Stat()
	if e1 != nil || e2 != nil || !os.SameFile(a, b) {
		return false
	}
	files, err := other.Readdirnames(3)
	if err != nil || len(files) != 2 {
		return false
	}
	text := make([]byte, len(binding))
	var head [100]byte
	// Legacy sees this same reserved name, but its marker and header parser
	// cannot recognize these bytes. Never write an intermediate NJQ2 marker.
	return prefix(protectedChild(dir, pairedMarker), 0400, text) && string(text) == binding &&
		prefix(protectedChild(dir, dbName), 0600, head[:]) && string(head[:16]) == "SQLite format 3\x00" &&
		head[18] == 1 && head[19] == 1 && binary.BigEndian.Uint32(head[60:64]) == protectedVersion &&
		string(head[68:72]) == protectedFormat
}

func protectedIdentity(ctx context.Context, root string, owner Owner, domain string, create *PairIdentity) (*ProtectedIdentityLease, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if owner.ProjectID <= 0 || owner.EnvironmentID <= 0 || !validDomain(domain) || !strings.HasSuffix(domain, ".test") {
		return nil, ErrInvalid
	}
	dirParent, err := protectedpath.OpenParent(root)
	if err != nil {
		return nil, ErrLab
	}
	defer dirParent.Close()
	child := protectedChild(dirParent, filepath.Base(root))
	if create != nil && os.Mkdir(child, 0700) != nil {
		return nil, ErrLab
	}
	if !private(root) {
		return nil, ErrLab
	}
	dir, err := os.OpenFile(child, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrLab
	}
	ok := false
	defer func() {
		if !ok {
			_ = dir.Close()
		}
	}()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrLocked
	}
	db := protectedChild(dir, dbName)
	if create != nil && newFile(db, 0600, "") != nil {
		return nil, ErrLab
	}
	binding := protectedBinding(dir, owner)
	if create != nil {
		if binding == "" || initProtectedDB(ctx, db, binding, *create) != nil ||
			newFile(protectedChild(dir, pairedMarker), 0400, binding) != nil || dir.Sync() != nil || dirParent.Sync() != nil {
			return nil, ErrLab
		}
	}
	if !protectedPinned(dir, root, binding, owner) {
		return nil, ErrLab
	}
	p, err := verifyProtectedDB(ctx, db, binding, domain)
	if err != nil || create != nil && p != *create || !protectedPinned(dir, root, binding, owner) {
		return nil, ErrLab
	}
	tag := fmt.Sprintf("%x", sha256.Sum256([]byte("noust/job-pair/v3/identity-only\x00"+binding+"\x00"+p.Generation+"\x00"+p.Workspace+"\x00"+p.Domain)))
	ok = true
	return &ProtectedIdentityLease{dir: dir, pair: p, tag: tag}, nil
}

func protectedSQLite(path string, query string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: query}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, ErrLab
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func initProtectedDB(ctx context.Context, path, binding string, p PairIdentity) error {
	db, err := protectedSQLite(path, "mode=rw&_busy_timeout=0&_synchronous=FULL&_txlock=immediate")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrLab
	}
	defer tx.Rollback()
	for _, ddl := range []string{fmt.Sprintf("PRAGMA application_id=%d", protectedApplication),
		fmt.Sprintf("PRAGMA user_version=%d", protectedVersion), identityDDL, pairDDL, protectedPolicyDDL} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return ErrLab
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO lab_identity VALUES(1,?)", binding); err != nil {
		return ErrLab
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO paired_identity VALUES(1,?,?,?)", p.Generation, p.Workspace, p.Domain); err != nil {
		return ErrLab
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO protected_policy VALUES(1,1,0)"); err != nil || tx.Commit() != nil {
		return ErrLab
	}
	return nil
}

func verifyProtectedDB(ctx context.Context, path, binding, domain string) (PairIdentity, error) {
	db, err := protectedSQLite(path, "mode=ro&immutable=1&_busy_timeout=0&_query_only=1")
	if err != nil {
		return PairIdentity{}, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return PairIdentity{}, ErrLab
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return PairIdentity{}, ErrLab
	}
	var queryOnly, trusted int
	if conn.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly) != nil || queryOnly != 1 ||
		conn.QueryRowContext(ctx, "PRAGMA trusted_schema").Scan(&trusted) != nil || trusted != 0 {
		return PairIdentity{}, ErrLab
	}
	var pins bool
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM main.sqlite_schema)=3
		AND (SELECT count(*) FROM main.sqlite_schema WHERE sql IN (?,?,?))=3`,
		identityDDL, pairDDL, protectedPolicyDDL).Scan(&pins); err != nil || !pins {
		return PairIdentity{}, ErrLab
	}
	var p PairIdentity
	var check, found string
	var rev int64
	var frozen bool
	if conn.QueryRowContext(ctx, "PRAGMA main.integrity_check(1)").Scan(&check) != nil || check != "ok" ||
		conn.QueryRowContext(ctx, "SELECT binding FROM lab_identity WHERE id=1").Scan(&found) != nil || found != binding ||
		conn.QueryRowContext(ctx, "SELECT generation,workspace,domain FROM paired_identity WHERE id=1").Scan(&p.Generation, &p.Workspace, &p.Domain) != nil ||
		!p.valid() || p.Domain != domain ||
		conn.QueryRowContext(ctx, "SELECT revision,frozen FROM protected_policy WHERE id=1").Scan(&rev, &frozen) != nil ||
		rev != 1 || frozen {
		return PairIdentity{}, ErrLab
	}
	return p, nil
}
