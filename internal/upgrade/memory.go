// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"

	"github.com/mattn/go-sqlite3"
)

// Bound the imported file, not peak RSS. SQLite needs separate space for a
// growing working copy, page cache and in-memory journal during the rehearsal.
const MaxSnapshotBytes = 32 << 20

// Only accept a complete rollback-mode image. In particular, never change
// the WAL format bytes to force SQLite to open a possibly stale main file.
// The caller must independently establish ownership, provenance and absence
// of writers/sidecars. A file header cannot prove any of these properties.
func standalone(b []byte) bool {
	if len(b) < 512 || len(b) > MaxSnapshotBytes ||
		!bytes.HasPrefix(b, []byte("SQLite format 3\x00")) || b[18] != 1 || b[19] != 1 {
		return false
	}
	size := int(binary.BigEndian.Uint16(b[16:18]))
	if size == 1 {
		size = 65536
	}
	return size >= 512 && size&(size-1) == 0 && len(b)%size == 0 &&
		uint32(len(b)/size) == binary.BigEndian.Uint32(b[28:32]) &&
		bytes.Equal(b[24:28], b[92:96])
}

func memory(ctx context.Context, use func(*sql.Conn) error) error {
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on&_txlock=immediate&_busy_timeout=0")
	if err != nil {
		return ErrSnapshot
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return ErrSnapshot
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA journal_mode=MEMORY"); err != nil {
		return ErrSnapshot
	}
	return use(conn)
}

// The bundled driver's Deserialize copies into a fixed-size SQLite buffer.
// Back it up to an independent, growable :memory: database. Never pad, patch,
// run SQL supplied by, or return any part of the original image.
func load(ctx context.Context, dst *sql.Conn, image []byte) error {
	return memory(ctx, func(src *sql.Conn) error {
		return src.Raw(func(raw any) error {
			from, ok := raw.(*sqlite3.SQLiteConn)
			if !ok || from.Deserialize(image, "main") != nil {
				return ErrSnapshot
			}
			return dst.Raw(func(raw any) error {
				to, ok := raw.(*sqlite3.SQLiteConn)
				if !ok {
					return ErrSnapshot
				}
				b, err := to.Backup("main", from, "main")
				if err != nil {
					return ErrSnapshot
				}
				defer b.Finish()
				// Private handles have no concurrent writers. Reject a
				// locked or non-progressing backup rather than spinning.
				left := len(image)/512 + 1
				for {
					if err := ctx.Err(); err != nil {
						return err
					}
					done, err := b.Step(64)
					if err != nil {
						return ErrSnapshot
					}
					if done {
						return nil
					}
					remaining := b.Remaining()
					if remaining <= 0 || remaining >= left {
						return ErrSnapshot
					}
					left = remaining
				}
			})
		})
	})
}
