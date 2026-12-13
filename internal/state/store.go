// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package state reads an operator-supplied, closed, standalone snapshot of
// Noust's v18 SQLite inventory. Never point it at a running installation:
// immutable SQLite does not coordinate with writers. No path discovery,
// schema creation, migration, decryption, live probes or permission changes.
//
// This is a whole-inventory reader for a trusted operator. Owner filters
// narrow queries; they do not establish a caller's authorization.
package state

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/mattn/go-sqlite3"
)

const SchemaVersion = 18

// StaticDemoID marks the opt-in v2 synthetic catalog. It is used only to
// restrict presentation; it grants no write access or account permissions.
const StaticDemoID = 0x4e444d32

var (
	ErrNotFound      = errors.New("record not found")
	ErrInvalidFilter = errors.New("invalid snapshot query")
	ErrSnapshot      = errors.New("expected a private, standalone SQLite snapshot at an absolute path")
	ErrSchema        = errors.New("expected a Noust schema v18 snapshot with inventory and deployment tables")
	ErrRead          = errors.New("could not read snapshot")
)

// Store is safe for concurrent queries. Keep the underlying snapshot
// unchanged for the lifetime of the Store. Close it before replacing the file.
type Store struct {
	db         *sql.DB
	staticDemo bool
	// Unfiltered slice capacity only, never any query results. The store
	// serves a single immutable file, and this bound cannot affect matches.
	appCapacity atomic.Int32
}

func SQLiteVersion() string {
	version, _, _ := sqlite3.Version()
	return version
}

func snapshotFile(path string) (os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrSnapshot
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, ErrSnapshot
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 ||
		(fi.Mode().Perm() != 0600 && fi.Mode().Perm() != 0400) {
		return nil, ErrSnapshot
	}
	// immutable=1 ignores the WAL. Failing closed avoids reporting a stale
	// snapshot (or treating a hot rollback journal as a clean database).
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return nil, ErrSnapshot
		}
	}
	return fi, nil
}

// Open never creates a missing database. Use a dedicated directory controlled
// by the operator and a 0400 or 0600 snapshot produced by SQLite's backup API.
func Open(path string) (*Store, error) {
	before, err := snapshotFile(path)
	if err != nil {
		return nil, err
	}
	// Keep a small, connection-local set of prepared programs. The driver
	// resets statements and clears bindings between queries; it does not
	// retain result rows or bypass context cancellation. SQL text always
	// comes from fixed clauses, never from caller-provided values.
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_query_only=1&_stmt_cache_size=12"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, ErrRead
	}
	// Keep one physical handle pinned instead of reopening by pathname for
	// concurrent callers. database/sql waits for it with the query context.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := verify(db); err != nil {
		db.Close()
		return nil, err
	}
	// Don't mislabel synthetic registrations as healthy deployments.
	// A mismatched wrapper is neither a valid demo nor an ordinary source.
	var appID, staticMarkers int64
	if db.QueryRow("PRAGMA application_id").Scan(&appID) != nil ||
		db.QueryRow("SELECT count(*) FROM main.sqlite_schema WHERE name='demo_static_v2' COLLATE NOCASE AND type='table'").Scan(&staticMarkers) != nil ||
		(appID == StaticDemoID) != (staticMarkers == 1) {
		db.Close()
		return nil, ErrSchema
	}
	after, err := snapshotFile(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		db.Close()
		return nil, ErrSnapshot
	}
	return &Store{db: db, staticDemo: appID == StaticDemoID}, nil
}

func verify(db *sql.DB) error {
	if _, err := db.Exec("PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return ErrRead
	}
	var readOnly int
	if err := db.QueryRow("PRAGMA query_only").Scan(&readOnly); err != nil || readOnly != 1 {
		return ErrRead
	}
	// Require ordinary tables, not views or virtual tables presenting
	// unrelated data under inventory names. Use Noust's migration ledger,
	// not SQLite's unrelated PRAGMA user_version.
	var count, version int
	err := db.QueryRow(`SELECT count(*) FROM pragma_table_list
		WHERE schema='main' AND type='table' AND name IN
		('schema_version','apps','services','teams','projects','environments','app_tags','deployments')`).Scan(&count)
	if err != nil || count != 8 {
		return ErrSchema
	}
	if err := db.QueryRow("SELECT MAX(version) FROM schema_version").Scan(&version); err != nil || version != SchemaVersion {
		return ErrSchema
	}
	// Check the required columns too: a half-migrated inventory must fail
	// at startup even if someone has already advanced its version row.
	for _, query := range []string{appsQuery, deploymentPageQuery} {
		stmt, err := db.Prepare(query)
		if err != nil {
			return ErrSchema
		}
		if err := stmt.Close(); err != nil {
			return ErrRead
		}
	}
	return nil
}

// StaticDemo indicates inert metadata only. Do not treat these as served
// sites or expose the incomplete synthetic profile in the operator viewer.
func (s *Store) StaticDemo() bool { return s != nil && s.staticDemo }

func (s *Store) Close() error {
	return s.db.Close()
}

// SQLite conversion errors can contain entire cell values. Do not put
// those (or raw filesystem errors) into HTTP responses or diagnostics.
func readError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return ErrRead
	}
	return nil
}
