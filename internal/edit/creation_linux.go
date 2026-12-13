// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/projectshape"
)

func demoDisplayName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "-") && strings.TrimSpace(name) == name &&
		utf8.ValidString(name) && utf8.RuneCountInString(name) <= 80 &&
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) }) < 0
}

// A separate authorizer applies only to a verified synthetic generation.
// Imported snapshots use the original whitelist and can never insert owners.
func demoAuthorization(c change) func(int, string, string, string) int {
	return func(op int, table, column, db string) int {
		if op == sqlite3.SQLITE_SELECT || op == sqlite3.SQLITE_TRANSACTION {
			return sqlite3.SQLITE_OK
		}
		if db != "main" {
			return sqlite3.SQLITE_DENY
		}
		switch op {
		case sqlite3.SQLITE_READ:
			if c.op == "app-create" && ((table == "apps" && (column == "domain" || column == "id")) ||
				(table == "domains" && column == "domain")) {
				return sqlite3.SQLITE_OK
			}
			if ((table == "teams" || table == "projects" || table == "environments") &&
				(column == "id" || column == "slug" || column == "created_at")) ||
				(table == "projects" && column == "team_id") || (table == "environments" && column == "project_id") {
				return sqlite3.SQLITE_OK
			}
		case sqlite3.SQLITE_INSERT:
			if c.op == "app-create" && (table == "apps" || table == "domains") {
				return sqlite3.SQLITE_OK
			}
			if c.op == "create" && (table == "environments" || table == "projects" && c.create.Kind == "project") {
				return sqlite3.SQLITE_OK
			}
		case sqlite3.SQLITE_UPDATE:
			if table == "demo_binding" && column == "parent_sha" {
				return sqlite3.SQLITE_OK
			}
			if c.scoped && column == "name" && (c.op == "project" && table == "projects" || c.op == "environment" && table == "environments") {
				return sqlite3.SQLITE_OK
			}
		}
		return sqlite3.SQLITE_DENY
	}
}

// One transaction, one clock reading and an exact parent path. A rejected
// production insert leaves neither the project nor a consumed ID behind.
func insertOwner(ctx context.Context, tx *sql.Tx, spec projectshape.Creation) (any, error) {
	var parent int64
	var err error
	switch spec.Kind {
	case "project":
		err = uniqueTarget(ctx, tx, "SELECT id FROM teams WHERE slug=?", []any{spec.Team}, &parent)
	case "environment":
		err = uniqueTarget(ctx, tx, `SELECT p.id FROM projects p JOIN teams t ON p.team_id=t.id
			WHERE t.slug=? AND p.slug=?`, []any{spec.Team, spec.Project}, &parent)
	default:
		return nil, errArguments
	}
	if err != nil {
		return nil, err
	}
	if parent <= 0 {
		return nil, errMetadata
	}
	now := float64(time.Now().UTC().UnixMicro()) / 1e6
	const project = `INSERT INTO projects(team_id,slug,name,created_at,created_by) VALUES(?,?,?,?,'cli')`
	const environment = `INSERT INTO environments(project_id,slug,name,created_at,created_by) VALUES(?,?,?,?,'cli')`
	insert := func(query string, owner int64, slug, name string) (int64, error) {
		r, err := tx.ExecContext(ctx, query, owner, slug, name, now)
		if err != nil {
			var cause sqlite3.Error
			if errors.As(err, &cause) && cause.ExtendedCode == sqlite3.ErrConstraintUnique {
				return 0, errDuplicate
			}
			return 0, errMetadata
		}
		n, err := r.RowsAffected()
		if err != nil || n != 1 {
			return 0, errMetadata
		}
		id, err := r.LastInsertId()
		if err != nil || id <= 0 {
			return 0, errMetadata
		}
		return id, nil
	}
	row := map[string]any{"team": spec.Team, "slug": spec.Slug, "name": spec.Name, "created_at": now}
	result := map[string]any{spec.Kind: row}
	if spec.Kind == "environment" {
		id, e := insert(environment, parent, spec.Slug, spec.Name)
		if e != nil {
			return nil, e
		}
		row["id"], row["project"], row["project_id"] = id, spec.Project, parent
		return result, nil
	}
	id, err := insert(project, parent, spec.Slug, spec.Name)
	if err != nil {
		return nil, err
	}
	production, err := insert(environment, id, projectshape.ProductionSlug, projectshape.ProductionName)
	if err != nil {
		return nil, err
	}
	row["id"], row["team_id"] = id, parent
	result["production"] = map[string]any{"id": production, "project_id": id, "slug": projectshape.ProductionSlug,
		"name": projectshape.ProductionName, "created_at": now}
	return result, nil
}
