// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package accesssnapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/accessgo"
)

// Pin the complete fixture DDL, not just names. A generated column, different
// collation, view, replacement key or extra trigger must not alter decisions.
// See testdata/schema.sql and README.md for the exact Python provenance.
const schemaHash = "00295971b92a1b4df04c50f3fa5ae251d88ea60ac0b34aab1cdac89bd33d5443"

func schemaOK(ctx context.Context, conn *sql.Conn) bool {
	const query = "SELECT type, name, sql FROM main.sqlite_schema WHERE name NOT GLOB 'sqlite_*' ORDER BY name COLLATE BINARY"
	var readOnly, trusted int
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA query_only=ON"); err != nil ||
		conn.QueryRowContext(ctx, "PRAGMA query_only").Scan(&readOnly) != nil || readOnly != 1 ||
		conn.QueryRowContext(ctx, "PRAGMA trusted_schema").Scan(&trusted) != nil || trusted != 0 {
		return false
	}
	h := sha256.New()
	if !each(ctx, conn, query, func(row *sql.Rows) bool {
		var kind, name, ddl string
		if row.Scan(&kind, &name, &ddl) != nil {
			return false
		}
		for _, s := range []string{kind, name, ddl} {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
		return true
	}) || hex.EncodeToString(h.Sum(nil)) != schemaHash {
		return false
	}
	// foreign_key_check returns one row per violation. Any row or error fails.
	var ok string
	var version int64
	return conn.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&ok) == nil && ok == "ok" &&
		conn.QueryRowContext(ctx, "PRAGMA foreign_key_check").Scan() == sql.ErrNoRows &&
		conn.QueryRowContext(ctx, "SELECT version FROM main.schema_version ORDER BY version DESC LIMIT 1").Scan(&version) == nil && version == 18
}

// Once the schema is checked, even an accidental extra selected column must
// fail. No generic SQL interface, authentication fields or host settings.
var readable = map[string][]string{
	"accounts":        {"id", "status", "locked_until", "disabled_at"},
	"roles":           {"name", "kind", "permissions", "edited"},
	"account_roles":   {"account_id", "role", "position"},
	"team_members":    {"team_id", "account_id", "role"},
	"access_bindings": {"account_id", "scope_kind", "scope_id", "role"},
	// SQLite also reports a table-only read for a projection of just the rowid alias.
	"teams":        {"id", ""},
	"projects":     {"id", "team_id"},
	"environments": {"id", "project_id"},
	"apps":         {"id", "domain", "project_id", "environment_id"},
	"services":     {"id", "app_id", "name"},
}

func allowRead(op int, table, column, db string) int {
	if op == sqlite3.SQLITE_SELECT || op == sqlite3.SQLITE_READ && db == "main" && slices.Contains(readable[table], column) {
		return sqlite3.SQLITE_OK
	}
	return sqlite3.SQLITE_DENY
}

func load(ctx context.Context, r Request) (Snapshot, error) {
	data, err := fixture(r)
	if err != nil {
		return Snapshot{}, err
	}
	// No second pathname lookup by SQLite. One connection owns the entire
	// in-memory snapshot until evaluation is complete; nothing is cached.
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return Snapshot{}, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer conn.Close()
	if err = conn.Raw(func(driver any) error {
		return driver.(*sqlite3.SQLiteConn).Deserialize(data, "main")
	}); err != nil || !schemaOK(ctx, conn) {
		return Snapshot{}, ErrInvalid
	}
	if err = conn.Raw(func(driver any) error {
		driver.(*sqlite3.SQLiteConn).RegisterAuthorizer(allowRead)
		return nil
	}); err != nil {
		return Snapshot{}, err
	}
	return resolve(ctx, conn, r)
}

func resolve(ctx context.Context, conn *sql.Conn, r Request) (Snapshot, error) {
	a, ok := account(ctx, conn, r.AccountID)
	if !ok {
		return Snapshot{}, ErrInvalid
	}
	h, ok := hierarchy(ctx, conn)
	if !ok || h.ProjectTeam[r.ProjectID] != r.TeamID {
		return Snapshot{}, ErrInvalid
	}
	place := accessgo.Scope{Kind: accessgo.Project, ID: r.ProjectID}
	if r.Kind != Project {
		var appID, projectID, envID int64
		var domain string
		const app = "SELECT id,domain,project_id,CASE WHEN environment_id IS NULL THEN 0 ELSE environment_id END FROM main.apps WHERE id=? AND (environment_id IS NULL OR environment_id>0)"
		if !scan(conn.QueryRowContext(ctx, app, r.AppID), &appID, &domain, &projectID, &envID) ||
			appID != r.AppID || domain != r.Domain || projectID != r.ProjectID || envID != r.EnvironmentID {
			return Snapshot{}, ErrInvalid
		}
		if envID != 0 {
			if h.EnvironmentProject[envID] != projectID {
				return Snapshot{}, ErrInvalid
			}
			place = accessgo.Scope{Kind: accessgo.Environment, ID: envID}
		}
		if r.Kind == Service {
			var serviceID, owner int64
			var name string
			const service = "SELECT id,app_id,name FROM main.services WHERE id=?"
			if !scan(conn.QueryRowContext(ctx, service, r.ServiceID), &serviceID, &owner, &name) ||
				serviceID != r.ServiceID || owner != appID || name != r.ServiceName || strings.ContainsRune(name, 0) {
				return Snapshot{}, ErrInvalid
			}
		}
	}
	roles, ok := catalog(ctx, conn)
	if !ok {
		return Snapshot{}, ErrInvalid
	}
	policy, err := accessgo.Compile(a, roles, h)
	if err != nil {
		return Snapshot{}, ErrInvalid
	}
	return Snapshot{request: r, placement: place, policy: policy}, nil
}
