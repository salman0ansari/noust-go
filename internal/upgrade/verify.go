// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"database/sql"
	"strings"
)

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func version(ctx context.Context, q reader) (int, error) {
	var count, lo, hi int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*),MIN(version),MAX(version) FROM schema_version").Scan(&count, &lo, &hi); err != nil {
		return 0, ErrSchema
	}
	if hi > TargetVersion {
		return 0, ErrNewer
	}
	// A fresh store only stamps the current version. Subsequent climbs append
	// every intervening step and never delete older ledger entries.
	if lo < 1 || hi < 16 || count != hi-lo+1 {
		return 0, ErrSchema
	}
	return hi, nil
}

func exists(ctx context.Context, q reader, o object) (bool, error) {
	var kind string
	err := q.QueryRowContext(ctx, "SELECT type FROM sqlite_schema WHERE name=? COLLATE NOCASE", o.name).Scan(&kind)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil || kind != o.kind {
		return false, ErrSchema
	}
	return true, nil
}

func columnExists(ctx context.Context, q reader, c column) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_xinfo(?) WHERE name=? AND hidden=0)", c.table, c.name).Scan(&yes)
	return yes, err
}

// SQLite strips IF NOT EXISTS and the final semicolon in sqlite_schema.
// Explicitly admit the one late column that moves to the end on ALTER.
// A strict layout check refuses unsupported variants rather than equating
// two indexes by name or trusting a table that silently omitted a constraint.
func canonical(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(s), ";")), " ")
	s = strings.ReplaceAll(s, " ,", ",")
	return strings.ReplaceAll(s, " )", ")")
}

func matches(o object, actual string) bool {
	want := canonical(strings.Replace(o.ddl, " IF NOT EXISTS ", " ", 1))
	got := canonical(actual)
	if got == want {
		return true
	}
	if o.name != "assistant_proposals" {
		return false
	}
	const field = "template TEXT NOT NULL DEFAULT ''"
	relocated := strings.Replace(want, field+", ", "", 1)
	relocated = strings.TrimSuffix(relocated, ")") + ", " + field + ")"
	return got == relocated
}

// Early v18 builds lacked an entire fragment or one of three columns
// later folded into CREATE TABLE. Never admit arbitrary partial layouts.
func missingLate(o object, actual string) bool {
	want := canonical(strings.Replace(o.ddl, " IF NOT EXISTS ", " ", 1))
	switch o.name {
	case "assistant_proposals":
		want = strings.Replace(want, "template TEXT NOT NULL DEFAULT '', ", "", 1)
	case "assistant_settings":
		want = strings.Replace(want, ", private_host TEXT NOT NULL DEFAULT ''", "", 1)
	case "collected_backups":
		want = strings.Replace(want, "meta TEXT NOT NULL DEFAULT '{}', ", "", 1)
	default:
		return false
	}
	return canonical(actual) == want
}

func complete(ctx context.Context, q reader, r release) error {
	for _, o := range r.objects {
		var ddl string
		if err := q.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name=? AND type=?", o.name, o.kind).Scan(&ddl); err != nil || !matches(o, ddl) {
			return ErrSchema
		}
	}
	for _, c := range r.columns {
		var typ string
		var missing, pk, hidden int
		var dflt sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT type,"notnull",dflt_value,pk,hidden FROM pragma_table_xinfo(?) WHERE name=?`, c.table, c.name).Scan(&typ, &missing, &dflt, &pk, &hidden); err != nil || typ != "TEXT" || pk != 0 || hidden != 0 {
			return ErrSchema
		}
		if c.definition == "TEXT" {
			if missing != 0 || dflt.Valid {
				return ErrSchema
			}
		} else if missing != 1 || !dflt.Valid || c.definition != "TEXT NOT NULL DEFAULT "+dflt.String {
			return ErrSchema
		}
	}
	return nil
}

func verify(ctx context.Context, db *sql.Conn) error {
	v, err := version(ctx, db)
	if err != nil || v != TargetVersion {
		return ErrSchema
	}
	for _, r := range ladder {
		if err := complete(ctx, db, r); err != nil {
			return err
		}
	}
	return baseline(ctx, db)
}

func integrity(ctx context.Context, db *sql.Conn) error {
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil || result != "ok" {
		return ErrSnapshot
	}
	var problem int
	if err := db.QueryRowContext(ctx, "SELECT 1 FROM pragma_foreign_key_check LIMIT 1").Scan(&problem); err != sql.ErrNoRows {
		return ErrSchema
	}
	return nil
}
