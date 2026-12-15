// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

// ProtectedIdentity describes only an initialized synthetic identity, not
// an executable delivery profile or an authorization to apply a change.
type ProtectedIdentity struct {
	Revision int64
	Frozen   bool
}

func protectedFixture(f Fixture) bool {
	return canPair(f) && strings.HasPrefix(f.Ledger, "/tmp/") && strings.HasPrefix(f.Workspace.Root, "/tmp/")
}

func protectedScope(f Fixture) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("noust/static-pair/v3/identity-only\x00%d\x00%d\x00%s",
		f.Owner.ProjectID, f.Owner.EnvironmentID, f.Domain))))
}

// InitProtected creates a newly generated empty identity-only pair. Existing
// roots cannot be adopted. An interrupted init is not an executable profile
// and is never silently restarted or repaired here.
func InitProtected(ctx context.Context, f Fixture) error {
	if ctx == nil || ctx.Err() != nil || !protectedFixture(f) {
		return ErrFixture
	}
	// Verify both prospective spellings and the shared unmanaged parent
	// before creating either half. The standalone protected openers
	// perform the same check and create relative to a held descriptor.
	queueParent, err := protectedpath.OpenParent(f.Ledger)
	if err != nil {
		return ErrFixture
	}
	defer queueParent.Close()
	releaseParent, err := protectedpath.OpenParent(f.Workspace.Root)
	if err != nil {
		return ErrFixture
	}
	defer releaseParent.Close()
	qInfo, qErr := queueParent.Stat()
	rInfo, rErr := releaseParent.Stat()
	if qErr != nil || rErr != nil || !os.SameFile(qInfo, rInfo) {
		return ErrFixture
	}
	for _, path := range []string{f.Ledger, f.Workspace.Root} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return ErrFixture
		}
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return ErrFixture
	}
	p := release.Pair{Generation: hex.EncodeToString(random[:]), Scope: protectedScope(f)}
	workspace, err := f.Workspace.SeedProtectedPair(ctx, p)
	if err != nil {
		return err
	}
	p.Workspace = workspace
	lease, err := jobqueue.InitProtectedIdentity(ctx, f.Ledger, f.Owner, jobqueue.PairIdentity{
		Generation: p.Generation, Workspace: workspace, Domain: f.Domain,
	})
	if err != nil {
		return err
	}
	defer lease.Close()
	_, p.Ledger = lease.Identity()
	if err := f.Workspace.SealProtectedPair(ctx, p); err != nil {
		return err
	}
	return f.Workspace.ValidateProtectedPair(ctx, p)
}

// ValidateProtected checks the queue before the matching empty workspace
// and closes both leases. It performs no orphan/switch recovery, and returns
// no mutable queue, release handle or general job session.
func ValidateProtected(ctx context.Context, f Fixture) (ProtectedIdentity, error) {
	if ctx == nil || ctx.Err() != nil || !protectedFixture(f) {
		return ProtectedIdentity{}, ErrFixture
	}
	lease, err := jobqueue.OpenProtectedIdentity(ctx, f.Ledger, f.Owner, f.Domain)
	if err != nil {
		return ProtectedIdentity{}, err
	}
	defer lease.Close()
	id, tag := lease.Identity()
	p := release.Pair{Generation: id.Generation, Scope: protectedScope(f), Workspace: id.Workspace, Ledger: tag}
	if err := f.Workspace.ValidateProtectedPair(ctx, p); err != nil {
		return ProtectedIdentity{}, err
	}
	return ProtectedIdentity{Revision: 1, Frozen: false}, nil
}
