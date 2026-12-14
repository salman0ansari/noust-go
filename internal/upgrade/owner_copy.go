// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"github.com/mattn/go-sqlite3"
)

// OwnerCopyProof binds the final schema and permitted ownership rows of
// this operation. It must not be printed or treated as an access grant.
type OwnerCopyProof struct {
	graph  ownerGraph
	tables []string
}

func (OwnerCopyProof) String() string     { return "[private synthetic owner proof]" }
func (p OwnerCopyProof) GoString() string { return p.String() }

func (p OwnerCopyProof) Counts() (int, int, int) {
	return len(p.graph.teams), len(p.graph.projects), len(p.graph.envs)
}

// Verify rereads the actual closed staged bytes rather than just trusting
// the in-memory migration result. Only the same typed graph is acceptable.
func (p OwnerCopyProof) Verify(ctx context.Context, image []byte) error {
	if len(p.tables) == 0 {
		return ErrSchema
	}
	return withOwnerQuarantine(ctx, image, TargetVersion, p.tables, func(db *sql.Conn, policy *ownerReadPolicy) error {
		g, err := readOwnerGraph(ctx, db, TargetVersion, p.tables, policy)
		if err != nil || !p.graph.equal(g) {
			return ErrSchema
		}
		return nil
	})
}

// MakeSyntheticV17OwnerCopy projects only the admitted graph of a trusted
// closed v17 synthetic file. It never copies input bytes or runs its SQL on
// the writable destination. The source digest identifies bytes, not trust.
func MakeSyntheticV17OwnerCopy(ctx context.Context, input []byte, pin string) ([]byte, OwnerCopyProof, error) {
	if err := ctx.Err(); err != nil {
		return nil, OwnerCopyProof{}, err
	}
	if len(input) > MaxOwnerCopyBytes || !standalone(input) {
		return nil, OwnerCopyProof{}, ErrSnapshot
	}
	h := sha256.Sum256(input)
	if hex.EncodeToString(h[:]) != pin {
		return nil, OwnerCopyProof{}, ErrSnapshot
	}
	if copyV15Hash(copyV16Catalogue) != copyV16CatalogueSHA {
		return nil, OwnerCopyProof{}, ErrSchema
	}

	var image []byte
	var proof OwnerCopyProof
	err := memory(ctx, func(db *sql.Conn) error {
		// This initially empty connection only executes the built-in
		// pinned DDL and fixed upgrade registry. No raw input enters it.
		if _, err := db.ExecContext(ctx, copyV16Catalogue); err != nil {
			return ErrMigration
		}
		step, err := apply(ctx, db, ladder[0])
		if err != nil || !step.Advance || step.Version != 17 {
			return ErrMigration
		}
		trustedTables, err := ownerCatalogue(ctx, db, 17)
		if err != nil {
			return err
		}
		err = withOwnerQuarantine(ctx, input, 17, trustedTables, func(source *sql.Conn, policy *ownerReadPolicy) error {
			graph, err := readOwnerGraph(ctx, source, 17, trustedTables, policy)
			if err == nil {
				proof.graph = graph
			}
			return err
		})
		if err != nil {
			return err
		}
		if err := seedOwnerGraph(ctx, db, proof.graph); err != nil {
			return err
		}
		graph, err := readOwnerGraph(ctx, db, 17, trustedTables, nil)
		if err != nil || !proof.graph.equal(graph) {
			return ErrSchema
		}
		step, err = apply(ctx, db, ladder[1])
		if err != nil || !step.Advance || step.Version != TargetVersion {
			return ErrMigration
		}
		if proof.tables, err = ownerCatalogue(ctx, db, TargetVersion); err != nil {
			return err
		}
		graph, err = readOwnerGraph(ctx, db, TargetVersion, proof.tables, nil)
		if err != nil || !proof.graph.equal(graph) {
			return ErrSchema
		}
		var pages, size int64
		if db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages) != nil ||
			db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size) != nil ||
			size < 512 || size > 65536 || pages < 1 || pages > MaxOwnerCopyBytes/size {
			return ErrSnapshot
		}
		return db.Raw(func(raw any) error {
			c, ok := raw.(*sqlite3.SQLiteConn)
			if !ok {
				return ErrSnapshot
			}
			out, err := c.Serialize("main")
			image = out
			if err != nil {
				return ErrMigration
			}
			return nil
		})
	})
	if ctx.Err() != nil {
		clear(image)
		return nil, OwnerCopyProof{}, ctx.Err()
	}
	if err != nil {
		clear(image)
		switch err {
		case ErrSchema, ErrSnapshot, ErrMigration:
			return nil, OwnerCopyProof{}, err
		default:
			return nil, OwnerCopyProof{}, ErrMigration
		}
	}
	if len(image) > MaxOwnerCopyBytes || !standalone(image) {
		clear(image)
		return nil, OwnerCopyProof{}, ErrMigration
	}
	return image, proof, nil
}
