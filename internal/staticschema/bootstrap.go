// SPDX-License-Identifier: AGPL-3.0-or-later

// Package staticschema builds the ownership and static application metadata
// slice of a fresh Noust schema. It accepts only a disposable, privately held
// SQLite memory connection. It is not a migration, installer, or deployment.
package staticschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"

	"github.com/salman0ansari/noust-go/internal/ownerschema"
)

var (
	ErrBootstrap = errors.New("could not initialize static schema projection")

	//go:embed schema.sql
	schemaSQL string
)

// ApplicationID is NSS1, a partial projection, not a server schema version.
const ApplicationID = 0x4e535331

// Result names the default ownership chain. SourceVersion describes the
// reference only. The version ledger is deliberately empty.
type Result ownerschema.Result

// Bootstrap takes a never-used, exclusive :memory: connection with foreign
// keys on and temp_store=MEMORY. Keep it private and discard it on any error.
// The owner projection commits first. All five additional tables and their
// NSS1 marker commit together or fail together. A pre-existing database,
// even one that already contains only the owner slice, is never accepted.
func Bootstrap(ctx context.Context, conn *sql.Conn) (result Result, err error) {
	owner, err := ownerschema.Bootstrap(ctx, conn)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return Result{}, ErrBootstrap
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	var marker, count int
	if conn.QueryRowContext(ctx, "PRAGMA main.application_id").Scan(&marker) != nil || marker != ownerschema.ApplicationID {
		return Result{}, ErrBootstrap
	}
	if _, err := conn.ExecContext(ctx, schemaSQL); err != nil || !matchesCatalogue(ctx, conn) {
		return Result{}, ErrBootstrap
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA main.application_id=0x4e535331"); err != nil {
		return Result{}, ErrBootstrap
	}
	if conn.QueryRowContext(ctx, "PRAGMA main.application_id").Scan(&marker) != nil || marker != ApplicationID ||
		conn.QueryRowContext(ctx, "SELECT count(*) FROM main.schema_version").Scan(&count) != nil || count != 0 ||
		conn.QueryRowContext(ctx, "PRAGMA main.foreign_key_check").Scan() != sql.ErrNoRows {
		return Result{}, ErrBootstrap
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return Result{}, ErrBootstrap
	}
	committed = true
	return Result(owner), nil
}

// The Python fresh-store catalogue is an independent witness for the exact
// shape and order. Even a silently ignored CREATE (e.g. a missing ownership
// trigger) must not publish NSS1. Frame each UTF-8 field with a trailing NUL.
const catalogueSHA256 = "1f2b36e67c8eeb7055cb962b2503a4948483b44dc0cd117a06cc3cfa60f4c3ad"

func matchesCatalogue(ctx context.Context, conn *sql.Conn) bool {
	rows, err := conn.QueryContext(ctx, `
		SELECT type, name, tbl_name, ifnull(sql,'')
		FROM main.sqlite_schema
		WHERE tbl_name IN ('apps','sites','deployments','releases','domains')
		ORDER BY rowid`)
	if err != nil {
		return false
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var fields [4]string
		if rows.Scan(&fields[0], &fields[1], &fields[2], &fields[3]) != nil {
			return false
		}
		for _, field := range fields {
			h.Write([]byte(field))
			h.Write([]byte{0})
		}
	}
	return rows.Err() == nil && rows.Close() == nil && hex.EncodeToString(h.Sum(nil)) == catalogueSHA256
}
