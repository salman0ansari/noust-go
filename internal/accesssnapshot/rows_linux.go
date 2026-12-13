// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package accesssnapshot

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/salman0ansari/noust-go/internal/accessgo"
)

// SQLite is dynamically typed. Do not let database/sql coerce a BLOB into
// a role name, a string into an ID, or a NULL into an absent placement.
type cell struct{ dst any }

func (c cell) Scan(v any) error {
	switch dst := c.dst.(type) {
	case *int64:
		if n, ok := v.(int64); ok {
			*dst = n
			return nil
		}
	case *string:
		if s, ok := v.(string); ok {
			*dst = s
			return nil
		}
	}
	return ErrInvalid
}

func scan(row interface{ Scan(...any) error }, values ...any) bool {
	for i, dst := range values {
		values[i] = cell{dst}
	}
	return row.Scan(values...) == nil
}

// Bound both the file and rows considered per projection. Never publish a
// partial result on truncation, cancellation, a scan error or a close error.
func each(ctx context.Context, conn *sql.Conn, query string, visit func(*sql.Rows) bool, args ...any) bool {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return false
	}
	defer rows.Close()
	for n := 0; rows.Next(); n++ {
		if n >= 8192 || !visit(rows) {
			return false
		}
	}
	return rows.Err() == nil && rows.Close() == nil
}

func account(ctx context.Context, conn *sql.Conn, id int64) (accessgo.Account, bool) {
	var a accessgo.Account
	const active = "SELECT id,status FROM main.accounts WHERE id=? AND locked_until IS NULL AND disabled_at IS NULL"
	if !scan(conn.QueryRowContext(ctx, active, id), &a.ID, &a.Status) || a.ID != id || a.Status != "active" {
		return accessgo.Account{}, false
	}
	// The old accounts.role display mirror is never an authority.
	const roles = "SELECT account_id,role,position FROM main.account_roles WHERE account_id=? ORDER BY position,role"
	if !each(ctx, conn, roles, func(row *sql.Rows) bool {
		var actor, pos int64
		var name string
		if !scan(row, &actor, &name, &pos) || actor != id || pos != int64(len(a.Roles)) {
			return false
		}
		a.Roles = append(a.Roles, name)
		return true
	}, id) || len(a.Roles) == 0 {
		return accessgo.Account{}, false
	}
	a.Memberships = make(map[int64]string)
	const members = "SELECT account_id,team_id,role FROM main.team_members WHERE account_id=?"
	if !each(ctx, conn, members, func(row *sql.Rows) bool {
		var actor, team int64
		var role string
		if !scan(row, &actor, &team, &role) || actor != id {
			return false
		}
		a.Memberships[team] = role
		return true
	}, id) {
		return accessgo.Account{}, false
	}
	const grants = "SELECT account_id,scope_kind,scope_id,role FROM main.access_bindings WHERE account_id=?"
	if !each(ctx, conn, grants, func(row *sql.Rows) bool {
		var b accessgo.Binding
		var kind string
		if !scan(row, &b.AccountID, &kind, &b.Scope.ID, &b.Role) || b.AccountID != id {
			return false
		}
		b.Scope.Kind = accessgo.Kind(kind)
		a.Bindings = append(a.Bindings, b)
		return true
	}, id) {
		return accessgo.Account{}, false
	}
	return a, true
}

func hierarchy(ctx context.Context, conn *sql.Conn) (accessgo.Hierarchy, bool) {
	var h accessgo.Hierarchy
	if !each(ctx, conn, "SELECT id FROM main.teams", func(row *sql.Rows) bool {
		var id int64
		if !scan(row, &id) {
			return false
		}
		h.Teams = append(h.Teams, id)
		return true
	}) {
		return h, false
	}
	links := func(query string, parents map[int64]int64) bool {
		return each(ctx, conn, query, func(row *sql.Rows) bool {
			var id, parent int64
			if !scan(row, &id, &parent) {
				return false
			}
			parents[id] = parent
			return true
		})
	}
	h.ProjectTeam = make(map[int64]int64)
	h.EnvironmentProject = make(map[int64]int64)
	ok := links("SELECT id,team_id FROM main.projects", h.ProjectTeam) &&
		links("SELECT id,project_id FROM main.environments", h.EnvironmentProject)
	return h, ok
}

func catalog(ctx context.Context, conn *sql.Conn) ([]accessgo.Role, bool) {
	var roles []accessgo.Role
	known := accessgo.Permissions()
	required := map[string]bool{"viewer": true, "operator": true, "admin": true, "owner": true, "security": true, "auditor": true}
	const query = "SELECT name,kind,permissions,edited FROM main.roles"
	ok := each(ctx, conn, query, func(row *sql.Rows) bool {
		var r accessgo.Role
		var raw string
		var edited int64
		if !scan(row, &r.Name, &r.Kind, &raw, &edited) || (edited != 0 && (edited != 1 || r.Kind != "seeded")) ||
			len(raw) > 4096 || json.Unmarshal([]byte(raw), &r.Stored) != nil || len(r.Stored) < 2 || len(r.Stored) > len(known) {
			return false
		}
		// Even records that follow shipped permissions must be well formed.
		if !slices.Contains(r.Stored, accessgo.Self) || !slices.IsSorted(r.Stored) {
			return false
		}
		for i, name := range r.Stored {
			if !slices.Contains(known, name) || (i > 0 && name == r.Stored[i-1]) {
				return false
			}
		}
		r.Edited = edited == 1
		delete(required, r.Name)
		roles = append(roles, r)
		return true
	})
	return roles, ok && len(required) == 0
}
