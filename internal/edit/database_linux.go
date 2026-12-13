// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"database/sql"
	"net/url"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/state"
)

// The database driver sees only private, independently copied files. It is
// never asked to open an input path or a published generation for writing.
func sqlite(path, options string) *sql.DB {
	u := url.URL{Scheme: "file", Path: path, RawQuery: options}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil
	}
	db.SetMaxOpenConns(1)
	return db
}

func validate(ctx context.Context, path string, demo *demoLineage) error {
	reader, err := state.Open(path)
	if err != nil {
		return errVersion
	}
	if reader.Close() != nil {
		return errVersion
	}
	db := sqlite(path, "mode=ro&immutable=1&_query_only=1")
	if db == nil {
		return errVersion
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return errVersion
	}
	if demo == nil {
		// A synthetic fixture cannot silently become an imported snapshot
		// by losing the marker line or being copied to a fresh input path.
		var id, bindings int
		if db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id) != nil || id == demoAppID || id == state.StaticDemoID ||
			db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE name='demo_binding' COLLATE NOCASE").Scan(&bindings) != nil ||
			bindings != 0 {
			return errDemo
		}
	}
	var ok string
	if err = db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&ok); err != nil || ok != "ok" {
		return errVersion
	}
	// Noust's ownership guards on apps and other tables are legitimate.
	// None of the four metadata tables edited here needs a trigger. Only
	// accept ordinary columns: generated columns must not run on a write.
	// Replacing a tag set deletes whole rows; refuse unexpected extra fields.
	var count int
	const schema = `SELECT COUNT(*) FROM sqlite_schema s
	  WHERE s.type='table' AND s.name IN ('teams','projects','environments','app_tags')
	  AND NOT EXISTS (SELECT 1 FROM sqlite_schema t WHERE t.type='trigger' AND t.tbl_name=s.name COLLATE NOCASE)
	  AND NOT EXISTS (SELECT 1 FROM pragma_table_xinfo(s.name) WHERE hidden!=0)
	  AND (s.name!='app_tags' OR (SELECT COUNT(*) FROM pragma_table_xinfo(s.name))=3)`
	if err = db.QueryRowContext(ctx, schema).Scan(&count); err != nil || count != 4 {
		return errVersion
	}
	for _, q := range []string{
		"SELECT app_id,tag,created_at FROM app_tags",
		"SELECT id,slug,name,created_at FROM teams",
		"SELECT id,team_id,slug,name,created_at FROM projects",
		"SELECT id,project_id,slug,name,created_at FROM environments",
	} {
		stmt, err := db.PrepareContext(ctx, q)
		if err != nil || stmt.Close() != nil {
			return errVersion
		}
	}
	return nil
}

// Fail closed on indirect writes (including foreign-key actions), functions,
// attachment, DDL, and reads outside of the selected public columns.
func authorize(op int, table, column, db string) int {
	if op == sqlite3.SQLITE_SELECT || op == sqlite3.SQLITE_TRANSACTION {
		return sqlite3.SQLITE_OK
	}
	if db != "main" {
		return sqlite3.SQLITE_DENY
	}
	org := table == "teams" || table == "projects" || table == "environments"
	switch op {
	case sqlite3.SQLITE_READ:
		if (table == "apps" && (column == "id" || column == "domain")) ||
			(table == "app_tags" && (column == "app_id" || column == "tag")) ||
			(org && (column == "id" || column == "slug" || column == "created_at")) ||
			(table == "projects" && column == "team_id") || (table == "environments" && column == "project_id") {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_DELETE, sqlite3.SQLITE_INSERT:
		if table == "app_tags" {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_UPDATE:
		if org && column == "name" {
			return sqlite3.SQLITE_OK
		}
	}
	return sqlite3.SQLITE_DENY
}

func changeCandidate(ctx context.Context, path string, c change, demo *demoLineage, pin string) (any, error) {
	if c.op == "app-create" && (demo == nil || !demo.static) {
		return nil, errStatic
	}
	permission := authorize
	if demo != nil {
		if c.op != "create" && c.op != "app-create" && !c.scoped {
			return nil, errDemo
		}
		if err := demo.verify(ctx, path, pin); err != nil {
			return nil, err
		}
		permission = demoAuthorization(c)
	} else if c.op == "create" {
		return nil, errDemo
	}
	db := sqlite(path, "mode=rw&_journal_mode=DELETE&_txlock=immediate&_synchronous=FULL&_foreign_keys=1&_busy_timeout=0")
	if db == nil {
		return nil, errMetadata
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errMetadata
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return nil, errMetadata
	}
	err = conn.Raw(func(driver any) error {
		sqlite, ok := driver.(*sqlite3.SQLiteConn)
		if !ok {
			return errMetadata
		}
		sqlite.RegisterAuthorizer(permission)
		return nil
	})
	if err != nil {
		return nil, errMetadata
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, errMetadata
	}
	defer tx.Rollback()
	var value any
	switch c.op {
	case "app-create":
		value, err = insertStatic(ctx, tx, c.app)
	case "create":
		value, err = insertOwner(ctx, tx, c.create)
	default:
		value, err = c.apply(ctx, tx)
	}
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if demo != nil {
		// The revision link and the scoped edit must commit together.
		res, e := tx.ExecContext(ctx, "UPDATE demo_binding SET parent_sha=?", pin)
		if e != nil {
			return nil, errDemo
		}
		if n, e := res.RowsAffected(); e != nil || n != 1 {
			return nil, errDemo
		}
	}
	if tx.Commit() != nil {
		return nil, errMetadata
	}
	return value, nil
}
