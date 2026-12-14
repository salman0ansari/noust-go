// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/mattn/go-sqlite3"
)

const (
	// MaxOwnerCopyBytes applies before opening SQLite and before serializing.
	MaxOwnerCopyBytes = 8 << 20
	ownerV17Catalogue = "624776d9258b28e5332caaa80ac48106cc556febe6da91f2c17f28ef829a44ab"
	ownerV18Catalogue = "5e3307c236aca318dbc9bfa5762eee17a07d3689c2d1a90aa763d165553bcede"
)

func ownerCatalogue(ctx context.Context, db *sql.Conn, version int) ([]string, error) {
	var count int
	var digest string
	switch version {
	case 17:
		count, digest = 347, ownerV17Catalogue
	case 18:
		count, digest = 405, ownerV18Catalogue
	default:
		return nil, ErrSchema
	}
	const catalogue = `SELECT substr(type,1,16),substr(name,1,128),substr(tbl_name,1,128),
		substr(coalesce(sql,''),1,16384),typeof(sql),
		length(CAST(type AS BLOB)),length(CAST(name AS BLOB)),length(CAST(tbl_name AS BLOB)),
		length(CAST(coalesce(sql,'') AS BLOB))
		FROM main.sqlite_schema ORDER BY type,name LIMIT ?`
	rows, err := db.QueryContext(ctx, catalogue, count+1)
	if err != nil {
		return nil, ErrSchema
	}
	defer rows.Close()
	h := sha256.New()
	var tables []string
	for rows.Next() {
		count--
		var fields [4]string
		var bytes [4]int
		var sqlType string
		if count < 0 || rows.Scan(&fields[0], &fields[1], &fields[2], &fields[3], &sqlType,
			&bytes[0], &bytes[1], &bytes[2], &bytes[3]) != nil {
			return nil, ErrSchema
		}
		implicitIndex := fields[0] == "index" && strings.HasPrefix(fields[1], "sqlite_autoindex_")
		if implicitIndex {
			if sqlType != "null" || fields[3] != "" {
				return nil, ErrSchema
			}
		} else if sqlType != "text" || fields[3] == "" {
			return nil, ErrSchema
		}
		for i, field := range fields {
			if len(field) != bytes[i] || strings.IndexByte(field, 0) != -1 || !utf8.ValidString(field) {
				return nil, ErrSchema
			}
			h.Write([]byte(field))
			h.Write([]byte{0})
		}
		if fields[0] == "table" {
			tables = append(tables, fields[1])
		}
	}
	if rows.Err() != nil || rows.Close() != nil || count != 0 || hex.EncodeToString(h.Sum(nil)) != digest {
		return nil, ErrSchema
	}
	return tables, nil
}

type ownerReadPolicy struct {
	typed, canonicalDefaults bool
	tables                   map[string]bool
}

// SQLite 3.55 checks function authorization while preparing SQL that reads
// verified columns with function-bearing DEFAULTs. Permit the only such
// function in our pinned catalogue, and only during the fixed checks below
// and the fixed ledger projection. Before full catalogue validation the
// authorizer ignores this flag.
func (p *ownerReadPolicy) withCanonicalDefaults() func() {
	if p == nil {
		return func() {}
	}
	prior := p.canonicalDefaults
	p.canonicalDefaults = true
	return func() { p.canonicalDefaults = prior }
}

func (p *ownerReadPolicy) permits(op int, name, arg, database string) int {
	if database != "" && database != "main" {
		return sqlite3.SQLITE_DENY
	}
	allowed := false
	switch op {
	case sqlite3.SQLITE_SELECT:
		allowed = true
	case sqlite3.SQLITE_FUNCTION:
		switch arg {
		case "coalesce", "substr", "length", "typeof":
			allowed = true
		case "datetime":
			allowed = p.typed && p.canonicalDefaults && name == "" && database == ""
		}
	case sqlite3.SQLITE_READ:
		if database != "main" {
			break
		}
		switch name {
		case "sqlite_master", "sqlite_schema":
			switch arg {
			case "type", "name", "tbl_name", "sql":
				allowed = true
			}
		case "teams", "projects", "environments", "schema_version", "sqlite_sequence":
			allowed = p.typed && p.tables[name]
		default:
			// Only SELECT 1/EXISTS from a trusted literal table may
			// observe an unrelated table; no field of its rows is read.
			allowed = p.typed && p.tables[name] && arg == ""
		}
	case sqlite3.SQLITE_PRAGMA:
		switch name {
		case "query_only":
			allowed = arg == "" || arg == "ON"
		case "trusted_schema", "writable_schema":
			allowed = arg == "" || arg == "OFF"
		case "temp_store":
			allowed = arg == "" || arg == "MEMORY"
		case "foreign_keys", "application_id", "user_version":
			allowed = p.typed && arg == ""
		case "integrity_check":
			allowed = p.typed && arg == "1"
		case "foreign_key_check":
			allowed = p.typed && arg == ""
		}
	}
	if allowed {
		return sqlite3.SQLITE_OK
	}
	return sqlite3.SQLITE_DENY
}

// withOwnerQuarantine never backs up or copies input pages to a writable
// connection. SQLite still parses on-disk metadata: this is a constrained
// trusted synthetic input profile, not an untrusted SQLite parser sandbox.
func withOwnerQuarantine(ctx context.Context, image []byte, version int, trustedTables []string,
	read func(*sql.Conn, *ownerReadPolicy) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(image) > MaxOwnerCopyBytes || !standalone(image) {
		return ErrSnapshot
	}
	keys := make(map[string]bool, len(trustedTables))
	for _, name := range trustedTables {
		keys[name] = true
	}
	return memory(ctx, func(db *sql.Conn) error {
		// Restrict the initially empty quarantine too. The driver's fixed
		// internal in-memory reopen is not permitted to make this writable.
		if _, err := db.ExecContext(ctx, "PRAGMA query_only=ON; PRAGMA writable_schema=OFF"); err != nil {
			return ErrSnapshot
		}
		stream := ownerReadPolicy{tables: keys}
		if err := db.Raw(func(raw any) error {
			c, ok := raw.(*sqlite3.SQLiteConn)
			if !ok || c.Deserialize(image, "main") != nil {
				return ErrSnapshot
			}
			// Deserialize uses a fixed internal ATTACH. Install these
			// restrictions before any source SQL or catalogue read.
			c.SetLimit(sqlite3.SQLITE_LIMIT_ATTACHED, 0)
			c.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, 1<<20)
			c.SetLimit(sqlite3.SQLITE_LIMIT_SQL_LENGTH, 32<<10)
			c.SetLimit(sqlite3.SQLITE_LIMIT_EXPR_DEPTH, 128)
			c.SetLimit(sqlite3.SQLITE_LIMIT_VARIABLE_NUMBER, 64)
			c.RegisterAuthorizer(stream.permits)
			return nil
		}); err != nil {
			return ErrSnapshot
		}
		const harden = "PRAGMA query_only=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA writable_schema=OFF"
		if _, err := db.ExecContext(ctx, harden); err != nil {
			return ErrSnapshot
		}
		// Independently fence a failed authorizer installation. This
		// fixed metadata-only PRAGMA is never a permitted operation.
		var v int
		var refused sqlite3.Error
		err := db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&v)
		if !errors.As(err, &refused) || refused.Code != sqlite3.ErrAuth {
			return ErrSnapshot
		}
		if !ownerPragma(ctx, db, "PRAGMA query_only", 1) || !ownerPragma(ctx, db, "PRAGMA trusted_schema", 0) ||
			!ownerPragma(ctx, db, "PRAGMA temp_store", 2) || !ownerPragma(ctx, db, "PRAGMA writable_schema", 0) {
			return ErrSnapshot
		}
		if _, err := ownerCatalogue(ctx, db, version); err != nil {
			return err
		}
		stream.typed = true
		return read(db, &stream)
	})
}

func ownerPragma(ctx context.Context, db *sql.Conn, read string, expected int) bool {
	var actual int
	return db.QueryRowContext(ctx, read).Scan(&actual) == nil && actual == expected
}

func ownerIntegrity(ctx context.Context, db *sql.Conn, policy *ownerReadPolicy) error {
	if !ownerPragma(ctx, db, "PRAGMA main.application_id", 0) ||
		!ownerPragma(ctx, db, "PRAGMA main.user_version", 0) ||
		!ownerPragma(ctx, db, "PRAGMA foreign_keys", 1) {
		return ErrSchema
	}
	check := func() bool {
		defer policy.withCanonicalDefaults()()
		var result string
		return db.QueryRowContext(ctx, "PRAGMA main.integrity_check(1)").Scan(&result) == nil && result == "ok"
	}
	if !check() {
		return ErrSchema
	}
	rows, err := db.QueryContext(ctx, "PRAGMA main.foreign_key_check")
	if err != nil {
		return ErrSchema
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil || rows.Close() != nil {
		return ErrSchema
	}
	return nil
}
