// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ownerschema initializes only the ownership and role catalogue
// projection of Noust's fresh schema on an empty, private SQLite memory
// connection. It never creates an account or assigns a permission.
package ownerschema

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

var (
	ErrConnection = errors.New("expected a fresh, exclusive in-memory SQLite connection with foreign keys enabled")
	ErrBootstrap  = errors.New("could not initialize owner schema projection")

	//go:embed schema.sql
	schemaSQL string

	//go:embed roles.sql
	rolesSQL string
)

// SourceVersion identifies the reference, not a migration stamp.
// ApplicationID marks the partial projection as NOS1, never a server DB.
const (
	SourceVersion = 18
	ApplicationID = 0x4e4f5331
)

// Result identifies the single initial ownership chain, not an account.
type Result struct {
	Partial                          bool
	SourceVersion                    int
	TeamID, ProjectID, EnvironmentID int64
}

// Bootstrap requires a dedicated, never-used :memory: connection with
// foreign_keys=ON, temp_store=MEMORY and an in-memory transaction journal.
// The caller owns the connection and must not share or export it. An
// existing, attached or versioned store is never adopted or migrated.
func Bootstrap(ctx context.Context, conn *sql.Conn) (Result, error) {
	return bootstrap(ctx, conn, time.Now())
}

// Reject a named file or a second schema before starting a transaction.
// SQLite does not report whether an unnamed memory database is shared;
// a dedicated, caller-controlled connection is part of the contract.
func singleMemory(rows *sql.Rows) bool {
	defer rows.Close()
	var seq int
	var name, path string
	return rows.Next() && rows.Scan(&seq, &name, &path) == nil && seq == 0 && name == "main" && path == "" &&
		!rows.Next() && rows.Err() == nil && rows.Close() == nil
}

func fresh(ctx context.Context, conn *sql.Conn) bool {
	rows, err := conn.QueryContext(ctx, "PRAGMA database_list")
	if err != nil || !singleMemory(rows) {
		return false
	}
	var journal string
	if conn.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&journal) != nil || journal != "memory" {
		return false
	}
	for _, test := range []struct {
		query string
		want  int
	}{
		{"PRAGMA foreign_keys", 1}, {"PRAGMA temp_store", 2},
		{"PRAGMA query_only", 0}, {"PRAGMA writable_schema", 0}, {"PRAGMA ignore_check_constraints", 0},
		{"PRAGMA main.application_id", 0}, {"PRAGMA main.user_version", 0},
		{"PRAGMA main.schema_version", 0}, {"SELECT count(*) FROM main.sqlite_schema", 0},
	} {
		var got int
		if conn.QueryRowContext(ctx, test.query).Scan(&got) != nil || got != test.want {
			return false
		}
	}
	return true
}

func bootstrap(ctx context.Context, conn *sql.Conn, at time.Time) (result Result, err error) {
	if conn == nil || ctx == nil {
		return Result{}, ErrConnection
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if !fresh(ctx, conn) {
		return Result{}, ErrConnection
	}
	if _, e := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); e != nil {
		return Result{}, ErrConnection
	}
	committed := false
	defer func() {
		if !committed {
			// Cancellation must not cancel the rollback itself.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if !fresh(ctx, conn) {
		return Result{}, ErrConnection
	}
	if _, e := conn.ExecContext(ctx, "PRAGMA main.application_id=0x4e4f5331"); e != nil {
		return Result{}, ErrBootstrap
	}
	if _, e := conn.ExecContext(ctx, schemaSQL); e != nil {
		return Result{}, ErrBootstrap
	}

	// The Python fresh-store path calls ensure_default once. All three
	// owners share the same creation time and NULL creator.
	stamp := float64(at.Unix()) + float64(at.Nanosecond())/1e9
	insert := func(q string, args ...any) (int64, error) {
		r, e := conn.ExecContext(ctx, q, args...)
		if e != nil {
			return 0, ErrBootstrap
		}
		if n, e := r.RowsAffected(); e != nil || n != 1 {
			return 0, ErrBootstrap
		}
		id, e := r.LastInsertId()
		if e != nil || id <= 0 {
			return 0, ErrBootstrap
		}
		return id, nil
	}
	team, e := insert("INSERT INTO teams (slug,name,created_at) VALUES ('default','Default',?)", stamp)
	if e != nil {
		return Result{}, e
	}
	project, e := insert("INSERT INTO projects (team_id,slug,name,created_at) VALUES (?,'default','Default',?)", team, stamp)
	if e != nil {
		return Result{}, e
	}
	env, e := insert("INSERT INTO environments (project_id,slug,name,created_at) VALUES (?,'production','Production',?)", project, stamp)
	if e != nil {
		return Result{}, e
	}
	r, e := conn.ExecContext(ctx, rolesSQL, stamp)
	if e != nil {
		return Result{}, ErrBootstrap
	}
	if n, e := r.RowsAffected(); e != nil || n != 6 {
		return Result{}, ErrBootstrap
	}

	// A slice must not advertise itself as the complete v18 store. Leave
	// schema_version empty and verify ownership FKs before publishing.
	var marker, count int
	if conn.QueryRowContext(ctx, "PRAGMA main.application_id").Scan(&marker) != nil || marker != ApplicationID ||
		conn.QueryRowContext(ctx, "SELECT count(*) FROM schema_version").Scan(&count) != nil || count != 0 ||
		conn.QueryRowContext(ctx, "PRAGMA main.foreign_key_check").Scan() != sql.ErrNoRows {
		return Result{}, ErrBootstrap
	}
	if _, e = conn.ExecContext(ctx, "COMMIT"); e != nil {
		return Result{}, ErrBootstrap
	}
	committed = true
	return Result{Partial: true, SourceVersion: SourceVersion, TeamID: team, ProjectID: project, EnvironmentID: env}, nil
}
