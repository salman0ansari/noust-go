// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"github.com/mattn/go-sqlite3"
)

// These pins identify the only reviewed synthetic rollback-mode copies. A caller-supplied digest alone is not a provenance check.
const (
	CopyFixtureV15SHA256 = "d0be571eeea6a644709ae929266582926f140ae42e6412e63cf60dd76d999a59"
	CopyFixtureV16SHA256 = "e942a2f83a0321d23df8f571f0bf0bb2660a57efd9c6af15af8144b1bff75166"
	CopyFixtureSHA256    = "488c2a0f93985cb95d4456957aa695b487d0939cc00fba4c6fd61e39cc28c6e0"
	CopyFixtureDomain    = "migrating.example.test"
)

// CopyFixtureVersion returns the expected version of an exact allowed pin,
// or zero for any other pin. On-disk verification must still match both.
func CopyFixtureVersion(pin string) int {
	switch pin {
	case CopyFixtureV15SHA256:
		return 15
	case CopyFixtureV16SHA256:
		return 16
	case CopyFixtureSHA256:
		return 17
	default:
		return 0
	}
}

// MakeFixtureCopy advances only the three reviewed fixtures and returns the
// final standalone v18 image. It does not export an intermediate file,
// open paths, install, repair, or migrate other inputs.
func MakeFixtureCopy(ctx context.Context, input []byte) ([]byte, error) {
	return makeFixtureCopy(ctx, input, nil)
}

// afterV17 is an isolated in-package test observer, never set by callers.
func makeFixtureCopy(ctx context.Context, input []byte, afterV17 func() error) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !standalone(input) {
		return nil, ErrSnapshot
	}
	sum := sha256.Sum256(input)
	from := CopyFixtureVersion(hex.EncodeToString(sum[:]))
	if from == 0 {
		return nil, ErrSnapshot
	}

	var output []byte
	err := memory(ctx, func(db *sql.Conn) error {
		if err := load(ctx, db, input); err != nil {
			return err
		}
		switch from {
		case 15:
			if err := applyCopyV16(ctx, db); err != nil {
				return err
			}
		case 16:
			if err := checkCopyV16(ctx, db); err != nil {
				return err
			}
		}
		if from <= 16 {
			step, err := apply(ctx, db, ladder[0])
			if err != nil || !step.Advance || step.Version != 17 {
				return ErrMigration
			}
		}
		// Verify the complete v17 checkpoint again after its private
		// transaction commits, before starting the v18 transaction.
		if from == 15 {
			if !checkCopyV15Stage(ctx, db, 17) {
				return ErrSchema
			}
		} else if err := checkCopyV17(ctx, db); err != nil {
			return err
		}
		if from <= 16 && afterV17 != nil {
			if err := afterV17(); err != nil {
				return err
			}
		}
		step, err := apply(ctx, db, ladder[1])
		if err != nil || !step.Advance || step.Version != TargetVersion {
			return ErrMigration
		}
		if from == 15 {
			if !checkCopyV15Stage(ctx, db, TargetVersion) {
				return ErrSchema
			}
		} else if err := verifyExistingFixtureCopy(ctx, db); err != nil {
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

// The materializer only admits the canonical fixture ledgers [16] or
// [16,17], then proves the final [16,17,18]. Rehearse also supports
// separately stamped and partially advanced structural development copies.
func copyLedger(ctx context.Context, db *sql.Conn, want int) error {
	current, err := version(ctx, db)
	var count int
	if err != nil || current != want ||
		db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_version").Scan(&count) != nil || count != want-15 {
		return ErrSchema
	}
	return nil
}

func checkCopyV16(ctx context.Context, db *sql.Conn) error {
	if err := baseline(ctx, db); err != nil {
		return err
	}
	if err := copyLedger(ctx, db, 16); err != nil {
		return err
	}
	if err := absentCopyObjects(ctx, db, ladder[0].objects); err != nil {
		return err
	}
	return absentCopyV18(ctx, db)
}

func checkCopyV17(ctx context.Context, db *sql.Conn) error {
	if err := baseline(ctx, db); err != nil {
		return err
	}
	if err := copyLedger(ctx, db, 17); err != nil {
		return err
	}
	if err := complete(ctx, db, ladder[0]); err != nil {
		return err
	}
	return absentCopyV18(ctx, db)
}

func absentCopyObjects(ctx context.Context, db *sql.Conn, objects []object) error {
	for _, obj := range objects {
		present, err := exists(ctx, db, obj)
		if err != nil || present {
			return ErrSchema
		}
	}
	return nil
}

func absentCopyV18(ctx context.Context, db *sql.Conn) error {
	if err := absentCopyObjects(ctx, db, ladder[1].objects); err != nil {
		return err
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
	return verifyClosedFixtureCopy(ctx, image, verifyExistingFixtureCopy)
}

// VerifyV15FixtureCopy checks the independent zero-app v15-derived profile
// by rereading all closed v18 bytes. The v16/v17 profile stays separate.
func VerifyV15FixtureCopy(ctx context.Context, image []byte) error {
	return verifyClosedFixtureCopy(ctx, image, func(ctx context.Context, db *sql.Conn) error {
		if !checkCopyV15Stage(ctx, db, TargetVersion) {
			return ErrSchema
		}
		return nil
	})
}

func verifyExistingFixtureCopy(ctx context.Context, db *sql.Conn) error {
	if err := verify(ctx, db); err != nil {
		return err
	}
	return copyLedger(ctx, db, TargetVersion)
}

func verifyClosedFixtureCopy(ctx context.Context, image []byte, check func(context.Context, *sql.Conn) error) error {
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
		return check(ctx, db)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrMigration
	}
	return nil
}
