// SPDX-License-Identifier: AGPL-3.0-or-later

// Package freshschema verifies Noust's complete fresh SQLite layout in a
// throwaway private memory database. It neither inspects nor installs a store.
package freshschema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"

	_ "github.com/mattn/go-sqlite3"
)

// Report contains structural facts, never the connection, row values or SQL.
// SQLiteTables counts SQLite's own tables only. Indexes includes AutoIndexes.
type Report struct {
	ProductVersion     string `json:"product_version"`
	SchemaVersion      int    `json:"schema_version"`
	ApplicationTables  int    `json:"application_tables"`
	SQLiteTables       int    `json:"sqlite_tables"`
	ApplicationColumns int    `json:"application_columns"`
	Indexes            int    `json:"indexes"`
	AutoIndexes        int    `json:"auto_indexes"`
	Triggers           int    `json:"triggers"`
	ForeignKeys        int    `json:"foreign_keys"`
	RoleDefinitions    int    `json:"role_definitions"`
	Accounts           int    `json:"accounts"`
	Grants             int    `json:"grants"`
	Fingerprint        string `json:"fingerprint"`
	InMemoryOnly       bool   `json:"in_memory_only"`
	Installed          bool   `json:"installed"`
}

var (
	ErrCheck = errors.New("fresh schema check unavailable or inconsistent")

	//go:embed fixture.sql
	fixture string
)

// Pinned to Noust 4.3.0's _create_fresh_schema (7dc982b8). Neither digest
// depends on a local database, physical page allocation or current time.
const (
	structureSHA256 = "08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3"
	seedSHA256      = "ce6cc01a4a419c7669f0e781e0aea39f6d612b849905f004ae8db27ff77fa3c1"
)

// Check creates, checks and closes one unshared SQLite :memory: connection.
// Nothing is installed or returned for further use. Driver errors, including
// SQLite being unavailable in a non-cgo build, never expose SQL or row data.
func Check(ctx context.Context) (Report, error) {
	return checkedMemory(ctx, nil)
}

// The optional internal trial runs only after the canonical bootstrap
// commits. Only aggregate output survives closing this private connection.
func checkedMemory(ctx context.Context, trial func(*sql.Conn) error) (result Report, err error) {
	if ctx == nil {
		return Report{}, ErrCheck
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		return Report{}, ErrCheck
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	defer func() {
		if db.Close() != nil {
			result, err = Report{}, ErrCheck
		}
		if ctx.Err() != nil {
			result, err = Report{}, ctx.Err()
		}
	}()
	c, err := db.Conn(ctx)
	if err != nil {
		return Report{}, ErrCheck
	}
	defer func() {
		if c.Close() != nil {
			result, err = Report{}, ErrCheck
		}
	}()
	if _, err := c.ExecContext(ctx, "PRAGMA temp_store=MEMORY"); err != nil {
		return Report{}, ErrCheck
	}
	result, err = check(ctx, c)
	if err != nil || ctx.Err() != nil {
		return Report{}, ErrCheck
	}
	if trial != nil && (trial(c) != nil || !autoCommit(c, true)) {
		return Report{}, ErrCheck
	}
	return result, nil
}

// check has no exported connection-taking counterpart. The explicit
// transaction covers all DDL, the nine seed inserts, and the version row.
func check(ctx context.Context, c *sql.Conn) (Report, error) {
	if !fresh(ctx, c) {
		return Report{}, ErrCheck
	}
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return Report{}, ErrCheck
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = c.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if !autoCommit(c, false) {
		return Report{}, ErrCheck
	}
	if _, err := c.ExecContext(ctx, fixture); err != nil || ctx.Err() != nil {
		return Report{}, ErrCheck
	}
	// Only this private connection receives the reference version stamp.
	if _, err := c.ExecContext(ctx, "INSERT INTO schema_version (version) VALUES (?)", 18); err != nil {
		return Report{}, ErrCheck
	}
	r, ok := inspect(ctx, c)
	if !ok || ctx.Err() != nil || !autoCommit(c, false) {
		return Report{}, ErrCheck
	}
	if _, err := c.ExecContext(ctx, "COMMIT"); err != nil || !autoCommit(c, true) {
		return Report{}, ErrCheck
	}
	committed = true
	return r, nil
}

func autoCommit(c *sql.Conn, want bool) bool {
	var match bool
	err := c.Raw(func(dc any) error {
		state, ok := dc.(interface{ AutoCommit() bool })
		match = ok && state.AutoCommit() == want
		return nil
	})
	return err == nil && match
}

func fresh(ctx context.Context, c *sql.Conn) bool {
	if !autoCommit(c, true) {
		return false
	}
	var seq int
	var name, path string
	rows, err := c.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return false
	}
	defer rows.Close()
	if !rows.Next() || rows.Scan(&seq, &name, &path) != nil || seq != 0 || name != "main" || path != "" ||
		rows.Next() || rows.Err() != nil || rows.Close() != nil {
		return false
	}
	var journal string
	if c.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&journal) != nil || journal != "memory" {
		return false
	}
	for _, test := range []struct {
		q    string
		want int
	}{
		{"PRAGMA foreign_keys", 1}, {"PRAGMA temp_store", 2}, {"PRAGMA query_only", 0},
		{"PRAGMA writable_schema", 0}, {"PRAGMA ignore_check_constraints", 0},
		{"PRAGMA main.schema_version", 0}, {"PRAGMA main.user_version", 0}, {"PRAGMA main.application_id", 0},
		{"SELECT count(*) FROM main.sqlite_schema", 0}, {"SELECT total_changes()", 0},
	} {
		var got int
		if c.QueryRowContext(ctx, test.q).Scan(&got) != nil || got != test.want {
			return false
		}
	}
	return true
}

func inspect(ctx context.Context, c *sql.Conn) (Report, bool) {
	r := Report{ProductVersion: "4.3.0", InMemoryOnly: true}
	var changes int
	err := c.QueryRowContext(ctx, `
		SELECT (SELECT version FROM main.schema_version),
			count(*) FILTER (WHERE type='table' AND name NOT GLOB 'sqlite_*'),
			count(*) FILTER (WHERE type='table' AND name GLOB 'sqlite_*'),
			(SELECT count(*) FROM main.sqlite_schema AS s,pragma_table_xinfo(s.name)
			 WHERE s.type='table' AND s.name NOT GLOB 'sqlite_*'),
			count(*) FILTER (WHERE type='index'),
			count(*) FILTER (WHERE type='index' AND sql IS NULL),
			count(*) FILTER (WHERE type='trigger'),
			(SELECT count(*) FROM main.sqlite_schema AS s,pragma_foreign_key_list(s.name)
			 WHERE s.type='table'),
			(SELECT count(*) FROM main.roles),
			(SELECT count(*) FROM main.accounts),
			(SELECT count(*) FROM main.account_roles) + (SELECT count(*) FROM main.access_bindings)
				+ (SELECT count(*) FROM main.team_members),
			total_changes()
		FROM main.sqlite_schema`).Scan(
		&r.SchemaVersion, &r.ApplicationTables, &r.SQLiteTables, &r.ApplicationColumns,
		&r.Indexes, &r.AutoIndexes, &r.Triggers, &r.ForeignKeys,
		&r.RoleDefinitions, &r.Accounts, &r.Grants, &changes,
	)
	// Exactly nine non-account seed inserts plus one schema version. The
	// SQLite-managed sequence updates are not application row changes.
	if err != nil || changes != 10 || r.SchemaVersion != 18 || r.ApplicationTables != 183 || r.SQLiteTables != 1 ||
		r.ApplicationColumns != 1797 || r.Indexes != 213 || r.AutoIndexes != 141 || r.Triggers != 8 ||
		r.ForeignKeys != 87 || r.RoleDefinitions != 6 || r.Accounts != 0 || r.Grants != 0 {
		return Report{}, false
	}
	r.Fingerprint = fingerprint(ctx, c)
	var integrity string
	if r.Fingerprint != structureSHA256 || !matchesSeeds(ctx, c) ||
		c.QueryRowContext(ctx, "PRAGMA main.foreign_key_check").Scan() != sql.ErrNoRows ||
		c.QueryRowContext(ctx, "PRAGMA main.quick_check").Scan(&integrity) != nil || integrity != "ok" {
		return Report{}, false
	}
	return r, true
}

// Hash the original sqlite_schema row order, including all auto-index rows
// and sqlite_sequence. Each UTF-8 field ends in a NUL, including empty SQL.
func fingerprint(ctx context.Context, c *sql.Conn) string {
	rows, err := c.QueryContext(ctx, "SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY rowid")
	if err != nil {
		return ""
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var fields [4]string
		if rows.Scan(&fields[0], &fields[1], &fields[2], &fields[3]) != nil {
			return ""
		}
		for _, s := range fields {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
	}
	if rows.Err() != nil || rows.Close() != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The checked-in Python trace uses a fixed synthetic UNIX timestamp.
// The version's SQLite datetime('now') is checked for shape, not equality
// with a particular wall clock. Never read application or account records.
func matchesSeeds(ctx context.Context, c *sql.Conn) bool {
	var snapshots [][][]any
	for _, q := range seedQueries {
		data, err := readRows(ctx, c, q)
		if err != nil {
			return false
		}
		snapshots = append(snapshots, data)
	}
	raw, err := json.Marshal(snapshots)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) == seedSHA256
}

var seedQueries = [...]string{
	"SELECT version,applied_at=strftime('%Y-%m-%d %H:%M:%S',applied_at) FROM schema_version ORDER BY rowid",
	"SELECT * FROM teams ORDER BY rowid",
	"SELECT * FROM projects ORDER BY rowid",
	"SELECT * FROM environments ORDER BY rowid",
	"SELECT * FROM roles ORDER BY rowid",
	"SELECT * FROM sqlite_sequence ORDER BY rowid",
}

func readRows(ctx context.Context, c *sql.Conn, q string) ([][]any, error) {
	rows, err := c.QueryContext(ctx, q)
	if err != nil {
		return nil, ErrCheck
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, ErrCheck
	}
	data := [][]any{}
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if rows.Scan(ptrs...) != nil {
			return nil, ErrCheck
		}
		data = append(data, values)
	}
	if rows.Err() != nil || rows.Close() != nil {
		return nil, ErrCheck
	}
	return data, nil
}
