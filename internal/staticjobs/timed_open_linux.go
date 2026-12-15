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
	"path/filepath"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

// BindTimedFixture pins the outer fixture identity passed by a trusted local
// adapter. The scope seal also separates different initialized lineages at
// the same name. This is consistency evidence against mixups, not authority
// over a directory or authentication against its filesystem owner.
func BindTimedFixture(f Fixture, outer *os.File, scopeSeal string) (Fixture, error) {
	raw, err := hex.DecodeString(scopeSeal)
	if err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != scopeSeal {
		return Fixture{}, ErrFixture
	}
	pin, err := protectedpath.CaptureParent(outer)
	if err != nil {
		return Fixture{}, ErrFixture
	}
	f.timedParent, f.timedSalt = pin, scopeSeal
	return f, nil
}

func timedScope(f Fixture) string {
	base := fmt.Sprintf("noust/static-pair/v5/timed\x00%d\x00%d\x00%s",
		f.Owner.ProjectID, f.Owner.EnvironmentID, f.Domain)
	if f.timedSalt != "" {
		base += "\x00outer-seal/v1\x00" + f.timedSalt
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(base)))
}

// InitTimed creates new NJQ5/NRP5 siblings under an unmanaged private fixture
// parent. Existing roots and a partial init are never adopted or repaired.
func InitTimed(ctx context.Context, f Fixture, snapshot jobqueue.TimedSnapshot, clock func() time.Time) error {
	if !timedFixture(ctx, f, clock) || snapshot.Domain != f.Domain {
		return ErrFixture
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	if err := checkTimedSiblings(f); err != nil {
		return err
	}
	var gen [32]byte
	if _, err := rand.Read(gen[:]); err != nil {
		return ErrFixture
	}
	p := release.Pair{Generation: hex.EncodeToString(gen[:]), Scope: timedScope(f)}
	// Seed opens and releases the new inert peer to derive its identity.
	// Every operation requiring both leases acquires the ledger first.
	var err error
	p.Workspace, err = f.Workspace.SeedTimedPairPinned(ctx, p, f.timedParent)
	if err != nil {
		return err
	}
	q, err := jobqueue.InitTimedPairedPinned(ctx, f.Ledger, f.Owner, jobqueue.PairIdentity{
		Generation: p.Generation, Workspace: p.Workspace, Domain: f.Domain,
	}, snapshot, clock, f.timedParent)
	if err != nil {
		return err
	}
	defer q.Close()
	_, p.Ledger = q.Pair()
	if err := f.Workspace.SealTimedPairPinned(ctx, p, f.timedParent); err != nil {
		return err
	}
	w, err := f.Workspace.OpenTimedPairPinned(ctx, p, false, f.timedParent)
	if err != nil {
		return ErrReconcile
	}
	defer w.Close()
	state, err := q.TimedStatus(ctx)
	if err != nil || state != (jobqueue.TimedPolicyStatus{
		Manual: jobqueue.PolicyState{Revision: 1}, Target: snapshot.Target, Trigger: snapshot.Trigger, Rollout: snapshot.Rollout,
	}) || w.Clean(ctx) != nil {
		return ErrReconcile
	}
	return nil
}

func timedFixture(ctx context.Context, f Fixture, clock func() time.Time) bool {
	return ctx != nil && ctx.Err() == nil && clock != nil && protectedFixture(f)
}

func checkTimedSiblings(f Fixture) error {
	queue, err := protectedpath.OpenPinnedParent(f.Ledger, f.timedParent)
	if err != nil {
		return ErrFixture
	}
	defer queue.Close()
	peer, err := protectedpath.OpenPinnedParent(f.Workspace.Root, f.timedParent)
	if err != nil {
		return ErrFixture
	}
	defer peer.Close()
	a, ae := queue.Stat()
	b, be := peer.Stat()
	if ae != nil || be != nil || !os.SameFile(a, b) {
		return ErrFixture
	}
	for _, path := range []string{f.Ledger, f.Workspace.Root} {
		pinned := fmt.Sprintf("/proc/self/fd/%d/%s", queue.Fd(), filepath.Base(path))
		if _, err := os.Lstat(pinned); !errors.Is(err, os.ErrNotExist) {
			return ErrFixture
		}
	}
	return nil
}

// OpenTimed opens a clean pair, refuses any interrupted work, and retains
// both leases. The trusted clock is used only by fresh guard decisions.
func OpenTimed(ctx context.Context, f Fixture, clock func() time.Time) (*TimedSession, error) {
	return openTimed(ctx, f, clock, nil)
}

func openTimed(ctx context.Context, f Fixture, clock func() time.Time, observed func(string)) (*TimedSession, error) {
	return openTimedMode(ctx, f, clock, observed, false)
}

// RecoverTimed reconciles only recorded evidence and retires orphaned
// admissions. It never samples clock, constructs a review, or calls Switch.
// It closes both leases; live work needs a separate clean OpenTimed.
func RecoverTimed(ctx context.Context, f Fixture, clock func() time.Time) error {
	s, err := openTimedMode(ctx, f, clock, nil, true)
	if err != nil {
		return err
	}
	return s.Close()
}

func openTimedMode(ctx context.Context, f Fixture, clock func() time.Time, observed func(string), recovery bool) (*TimedSession, error) {
	return openTimedChecked(ctx, f, clock, observed, recovery, nil)
}

type timedEvidenceGuard func(context.Context, *jobqueue.Queue, *release.PairLease, jobqueue.PairedAttempt, bool) error

// The reviewed-artifact adapter can add a scope-specific, read-only
// correlation check with both leases held, before any reconciliation or
// orphan retirement. Established timed callers use the same nil guard.
func openTimedChecked(ctx context.Context, f Fixture, clock func() time.Time, observed func(string),
	recovery bool, guard timedEvidenceGuard) (*TimedSession, error) {
	if !timedFixture(ctx, f, clock) {
		return nil, ErrFixture
	}
	q, err := jobqueue.OpenTimedPairedPinned(ctx, f.Ledger, f.Owner, f.Domain, clock, f.timedParent)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = q.Close()
		}
	}()
	id, ledger := q.Pair()
	w, err := f.Workspace.OpenTimedPairPinned(ctx, release.Pair{
		Generation: id.Generation, Scope: timedScope(f), Workspace: id.Workspace, Ledger: ledger,
	}, recovery, f.timedParent)
	if err != nil {
		return nil, ErrReconcile
	}
	defer func() {
		if !keep {
			w.Close()
		}
	}()
	attempt, reserved, err := q.Attempt(ctx)
	if err != nil || reserved && !recovery {
		return nil, ErrReconcile
	}
	if guard != nil {
		if err := guard(ctx, q, w, attempt, reserved); err != nil {
			return nil, errors.Join(ErrReconcile, err)
		}
	}
	s := &TimedSession{f: f, q: q, w: w, recovery: recovery, observe: observed}
	if reserved {
		if _, err := s.resolve(ctx, attempt, true); err != nil {
			return nil, err
		}
	}
	if err := w.Clean(ctx); err != nil {
		return nil, ErrReconcile
	}
	if recovery {
		if err := q.PairedOrphans(ctx); err != nil {
			return nil, ErrReconcile
		}
	} else {
		for _, status := range []jobqueue.Status{jobqueue.Pending, jobqueue.Running} {
			j, err := q.List(ctx, jobqueue.Filter{Domain: f.Domain, Status: status, Limit: 1})
			if err != nil || len(j) != 0 {
				return nil, ErrReconcile
			}
		}
	}
	keep = true
	return s, nil
}
