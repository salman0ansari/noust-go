// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strings"
)

// The canonical v16 catalogue, including the eight ownership triggers.
// testdata/v16.sql reproduces this hash. Requiring an exact structural
// match is intentionally conservative: we cannot complete earlier, partial
// builds that require Python's team and permission backfills, and do not
// accept shared databases, foreign triggers or extension tables.
const baseObjects = 222 // 158 tables incl sqlite_sequence, 56 named indexes and 8 guards.
const baseDigest = "a940600e9cef2e5d3002ff933b674635e19ab51657c0c0f2627cc15c98306734"

// SQLite appends ALTER additions before the closing parenthesis. Ignore
// only known v18 approvals columns when verifying v16; they are verified
// separately at the end of their transaction. Partial sets are legitimate.
func beforeApprovals(ddl string) string {
	if !strings.HasSuffix(ddl, ")") {
		return ddl
	}
	rest := strings.TrimSuffix(ddl, ")")
	for {
		prev := rest
		for _, c := range ladder[1].columns {
			if c.table == "approval_requests" {
				rest = strings.TrimSuffix(rest, ", "+c.name+" "+c.definition)
			}
		}
		if rest == prev {
			return rest + ")"
		}
	}
}

func baseline(ctx context.Context, db *sql.Conn) error {
	var id int
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil || id != 0 {
		return ErrSchema
	}
	expected := make(map[string]object)
	for _, r := range ladder {
		for _, o := range r.objects {
			expected[o.name] = o
		}
	}
	// Read only schema metadata, bounded before crossing the driver boundary.
	// The base fingerprint excludes v17/v18 objects and all user rows.
	const query = `SELECT substr(type,1,16),substr(name,1,128),substr(tbl_name,1,128),substr(sql,1,16384),
        length(CAST(sql AS BLOB)),length(CAST(name AS BLOB)),length(CAST(tbl_name AS BLOB))
        FROM main.sqlite_schema WHERE sql IS NOT NULL ORDER BY type,name LIMIT ?`
	maxObjects := baseObjects + len(expected)
	rows, err := db.QueryContext(ctx, query, maxObjects+1)
	if err != nil {
		return ErrSchema
	}
	defer rows.Close()
	hash := sha256.New()
	for rows.Next() {
		maxObjects--
		if maxObjects < 0 {
			return ErrSchema
		}
		var kind, name, table, ddl string
		var sqlSize, nameSize, tableSize int
		if err := rows.Scan(&kind, &name, &table, &ddl, &sqlSize, &nameSize, &tableSize); err != nil ||
			sqlSize != len(ddl) || nameSize != len(name) || tableSize != len(table) {
			return ErrSchema
		}
		if o, ok := expected[name]; ok {
			if o.kind != kind || (!matches(o, ddl) && !missingLate(o, ddl)) {
				return ErrSchema
			}
			continue
		}
		if name == "approval_requests" {
			ddl = beforeApprovals(ddl)
		}
		for _, s := range []string{kind, name, table, ddl} {
			hash.Write([]byte(s))
			hash.Write([]byte{0})
		}
	}
	if rows.Err() != nil || hex.EncodeToString(hash.Sum(nil)) != baseDigest {
		return ErrSchema
	}
	return integrity(ctx, db)
}
