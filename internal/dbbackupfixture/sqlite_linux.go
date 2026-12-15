// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package dbbackupfixture

import (
	"context"
	"database/sql"

	sqlite "github.com/mattn/go-sqlite3"
)

func inMemoryRestore(ctx context.Context, rows []Row, expected string) ([]byte, error) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, ErrRestore
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, ErrRestore
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA page_size=4096"); err != nil {
		return nil, ErrRestore
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return nil, ErrRestore
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE restored_fixture (id INTEGER PRIMARY KEY, label TEXT) STRICT"); err != nil {
		return nil, ErrRestore
	}
	p, err := tx.PrepareContext(ctx, "INSERT INTO restored_fixture (id, label) VALUES (?, ?)")
	if err != nil {
		return nil, ErrRestore
	}
	for _, row := range rows {
		// Values never enter SQL text, an identifier, pragma or filename.
		if _, err := p.ExecContext(ctx, row.ID, row.Label); err != nil {
			p.Close()
			return nil, ErrRestore
		}
	}
	if p.Close() != nil || tx.Commit() != nil {
		return nil, ErrRestore
	}
	q, err := c.QueryContext(ctx, "SELECT id, label FROM restored_fixture ORDER BY id")
	if err != nil {
		return nil, ErrRestore
	}
	actual := make([]Row, 0, len(rows))
	for q.Next() {
		var item Row
		if err := q.Scan(&item.ID, &item.Label); err != nil {
			q.Close()
			return nil, ErrRestore
		}
		actual = append(actual, item)
	}
	if q.Err() != nil || q.Close() != nil || len(actual) != len(rows) || rowDigest(actual) != expected {
		q.Close()
		return nil, ErrRestore
	}
	var integrity string
	if err := c.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return nil, ErrRestore
	}
	var image []byte
	err = c.Raw(func(v any) error {
		conn, ok := v.(*sqlite.SQLiteConn)
		if !ok {
			return ErrRestore
		}
		var err error
		image, err = conn.Serialize("main")
		return err
	})
	if err != nil || ctx.Err() != nil {
		return nil, ErrRestore
	}
	return image, nil
}
