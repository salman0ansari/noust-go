// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"github.com/mattn/go-sqlite3"
)

// CopyFixtureSHA256 identifies the single reviewed synthetic rollback-mode
// v17 fixture. A caller-supplied digest alone is not a provenance check.
const (
	CopyFixtureSHA256 = "488c2a0f93985cb95d4456957aa695b487d0939cc00fba4c6fd61e39cc28c6e0"
	CopyFixtureDomain = "migrating.example.test"
)

// MakeFixtureCopy advances only the above fixture and returns the standalone
// v18 image. It does not open paths, install, repair, or migrate other inputs.
func MakeFixtureCopy(ctx context.Context, input []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !standalone(input) {
		return nil, ErrSnapshot
	}
	sum := sha256.Sum256(input)
	if hex.EncodeToString(sum[:]) != CopyFixtureSHA256 {
		return nil, ErrSnapshot
	}

	var output []byte
	err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, input); err != nil {
			return err
		}
		if err := checkCopyV17(ctx, db); err != nil {
			return err
		}
		step, err := apply(ctx, db, ladder[1])
		if err != nil || !step.Advance || step.Version != TargetVersion {
			return ErrMigration
		}
		if err := verify(ctx, db); err != nil {
			return err
		}
		// Bound the size before serializing, not only after driver allocation.
		var pages, size int64
		if db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages) != nil ||
			db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size) != nil ||
			size < 512 || size > 65536 || pages < 1 || pages > MaxSnapshotBytes/size {
			return ErrSnapshot
		}
		return db.Raw(func(raw any) error {
			conn, ok := raw.(*sqlite3.SQLiteConn)
			if !ok {
				return ErrSnapshot
			}
			var err error
			output, err = conn.Serialize("main")
			return err
		})
	})
	if err := ctx.Err(); err != nil {
		clear(output)
		return nil, err
	}
	if err != nil || !standalone(output) {
		clear(output)
		return nil, ErrMigration
	}
	return output, nil
}

// checkCopyV17 excludes partially advanced development/stamped variants.
// Rehearse deliberately supports those variants; materialization does not.
func checkCopyV17(ctx context.Context, db *sql.Conn) error {
	if err := baseline(ctx, db); err != nil {
		return err
	}
	v, err := version(ctx, db)
	if err != nil || v != 17 {
		return ErrSchema
	}
	if err := complete(ctx, db, ladder[0]); err != nil {
		return err
	}
	for _, obj := range ladder[1].objects {
		present, err := exists(ctx, db, obj)
		if err != nil || present {
			return ErrSchema
		}
	}
	for _, c := range ladder[1].columns {
		// v18-only tables and their columns were already excluded above.
		if c.table != "approval_requests" {
			continue
		}
		present, err := columnExists(ctx, db, c)
		if err != nil || present {
			return ErrSchema
		}
	}
	return nil
}

// VerifyFixtureCopy checks fresh bytes of a closed candidate against the full
// canonical v18 catalogue, migration ledger, SQLite and foreign-key checks.
// The caller must independently match these bytes to its complete staged image.
func VerifyFixtureCopy(ctx context.Context, image []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !standalone(image) {
		return ErrSnapshot
	}
	err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, image); err != nil {
			return err
		}
		return verify(ctx, db)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrMigration
	}
	return nil
}
