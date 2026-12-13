// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package upgrade rehearses Noust's v17 and v18 structural changes on a
// disposable, private, in-memory copy. It never installs an upgrade.
package upgrade

import (
	"context"
	"database/sql"
	"errors"
)

const TargetVersion = 18

var (
	ErrSnapshot  = errors.New("expected a complete standalone SQLite image")
	ErrSchema    = errors.New("unsupported or incomplete Noust schema")
	ErrNewer     = errors.New("snapshot requires a newer Noust release")
	ErrMigration = errors.New("schema rehearsal did not complete")
)

// Report describes only successful, verified changes to the discarded copy.
// All reported names come from the built-in registry, never from the input.
type Report struct {
	Rehearsal bool   `json:"rehearsal"`
	From      int    `json:"from"`
	To        int    `json:"to"`
	Steps     []Step `json:"steps"`
}

// Step records a single committed transaction. Advance is false for a
// development build that needs completion without a new version stamp.
// Columns are table.column additions to existing tables, not columns created
// as part of a new table.
type Step struct {
	Version int      `json:"version"`
	Release string   `json:"release"`
	Advance bool     `json:"advance"`
	Tables  []string `json:"tables"`
	Indexes []string `json:"indexes"`
	Columns []string `json:"columns"`
}

// Rehearse accepts only an already-owned, trusted and closed backup.
// Do not mutate snapshot until the function returns. Caller must establish
// provenance before loading bytes. No input path, DB handle or callback is
// accepted. A failed rehearsal never returns partial success or SQLite text.
func Rehearse(ctx context.Context, snapshot []byte) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if !standalone(snapshot) {
		return Report{}, ErrSnapshot
	}
	var report Report
	err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, snapshot); err != nil {
			return ErrSnapshot
		}
		var err error
		report, err = rehearse(ctx, db)
		return err
	})
	if ctx.Err() != nil {
		return Report{}, ctx.Err()
	}
	if err != nil {
		switch err {
		case ErrSnapshot, ErrSchema, ErrNewer:
			return Report{}, err
		default:
			return Report{}, ErrMigration
		}
	}
	return report, nil
}

func rehearse(ctx context.Context, db *sql.Conn) (Report, error) {
	var out Report
	if err := baseline(ctx, db); err != nil {
		return Report{}, err
	}
	from, err := version(ctx, db)
	if err != nil {
		return Report{}, err
	}
	out = Report{Rehearsal: true, From: from, To: from, Steps: []Step{}}
	for _, r := range ladder {
		step, err := apply(ctx, db, r)
		if err != nil {
			return Report{}, err
		}
		if step.Advance {
			out.To = step.Version
		}
		if step.Advance || len(step.Tables)+len(step.Indexes)+len(step.Columns) > 0 {
			out.Steps = append(out.Steps, step)
		}
	}
	if err := verify(ctx, db); err != nil {
		return Report{}, err
	}
	return out, nil
}

func apply(ctx context.Context, db *sql.Conn, r release) (Step, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Step{}, err
	}
	defer tx.Rollback()
	// Re-read inside the same transaction as the DDL and the stamp. A
	// partially stamped build is completed in place before climbing further.
	current, err := version(ctx, tx)
	if err != nil {
		return Step{}, err
	}
	if current < r.version-1 {
		return Step{}, ErrSchema
	}
	s := Step{Version: r.version, Release: r.first, Advance: current < r.version, Tables: []string{}, Indexes: []string{}, Columns: []string{}}
	for _, obj := range r.objects {
		present, err := exists(ctx, tx, obj)
		if err != nil {
			return Step{}, err
		}
		if present {
			continue
		}
		if _, err = tx.ExecContext(ctx, obj.ddl); err != nil {
			return Step{}, err
		}
		if obj.kind == "table" {
			s.Tables = append(s.Tables, obj.name)
		} else {
			s.Indexes = append(s.Indexes, obj.name)
		}
	}
	for _, c := range r.columns {
		found, err := columnExists(ctx, tx, c)
		if err != nil {
			return Step{}, err
		}
		if found {
			continue
		}
		// Identifiers and definitions are literals from the release
		// registry. No user-supplied SQL or names are interpolated.
		if _, err = tx.ExecContext(ctx, "ALTER TABLE "+c.table+" ADD COLUMN "+c.name+" "+c.definition); err != nil {
			return Step{}, err
		}
		s.Columns = append(s.Columns, c.table+"."+c.name)
	}
	if err := complete(ctx, tx, r); err != nil {
		return Step{}, err
	}
	if s.Advance {
		if _, err = tx.ExecContext(ctx, "INSERT INTO schema_version(version) VALUES(?)", r.version); err != nil {
			return Step{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Step{}, err
	}
	if err := tx.Commit(); err != nil {
		return Step{}, err
	}
	return s, nil
}
