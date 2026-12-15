// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

// InitProtectedPolicy creates a fresh, empty policy-only pair. No legacy or
// identity-only root can be adopted, and no job or activation API is created.
func InitProtectedPolicy(ctx context.Context, f Fixture) error {
	if ctx == nil || ctx.Err() != nil || !protectedFixture(f) {
		return ErrFixture
	}
	qParent, err := protectedpath.OpenParent(f.Ledger)
	if err != nil {
		return ErrFixture
	}
	defer qParent.Close()
	wParent, err := protectedpath.OpenParent(f.Workspace.Root)
	if err != nil {
		return ErrFixture
	}
	defer wParent.Close()
	qInfo, e1 := qParent.Stat()
	wInfo, e2 := wParent.Stat()
	if e1 != nil || e2 != nil || !os.SameFile(qInfo, wInfo) {
		return ErrFixture
	}
	for _, path := range []string{f.Ledger, f.Workspace.Root} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return ErrFixture
		}
	}
	var generation [32]byte
	if _, err := rand.Read(generation[:]); err != nil {
		return ErrFixture
	}
	p := release.Pair{Generation: hex.EncodeToString(generation[:]), Scope: jobqueue.ProtectedPolicyScope(f.Owner, f.Domain)}
	workspace, err := f.Workspace.SeedProtectedPolicyPair(ctx, p)
	if err != nil {
		return err
	}
	p, err = jobqueue.InitProtectedPolicyIdentity(ctx, f.Ledger, f.Owner, jobqueue.PairIdentity{
		Generation: p.Generation, Workspace: workspace, Domain: f.Domain,
	})
	if err != nil {
		return err
	}
	if err := f.Workspace.SealProtectedPolicyPair(ctx, p); err != nil {
		return err
	}
	_, err = ProtectedPolicyStatus(ctx, f)
	return err
}

func ProtectedPolicyStatus(ctx context.Context, f Fixture) (jobqueue.PolicyState, error) {
	if !protectedFixture(f) {
		return jobqueue.PolicyState{}, ErrFixture
	}
	return jobqueue.ProtectedPolicyStatus(ctx, f.Ledger, f.Owner, f.Domain, f.Workspace)
}

func ChangeProtectedPolicy(ctx context.Context, f Fixture, c jobqueue.PolicyChange) (jobqueue.PolicyResult, error) {
	if !protectedFixture(f) {
		return jobqueue.PolicyResult{}, ErrFixture
	}
	return jobqueue.ChangeProtectedPolicy(ctx, f.Ledger, f.Owner, f.Domain, f.Workspace, c)
}
