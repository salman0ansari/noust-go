// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package release

import "context"

// SeedTimedPair creates a fresh NRP5 synthetic peer. It does not adopt an
// earlier workspace or retain a workspace lease before the ledger exists.
func (w PrivateWorkspace) SeedTimedPair(ctx context.Context, p Pair) (string, error) {
	return w.seedProtectedPair(ctx, p, timedPairProfile)
}

// SealTimedPair is called while the new NJQ5 ledger is still leased.
func (w PrivateWorkspace) SealTimedPair(ctx context.Context, p Pair) error {
	return w.sealProtectedPair(ctx, p, timedPairProfile)
}

// OpenTimedPair verifies the matching NRP5 workspace after the dedicated
// NJQ5 lease has been acquired. A reconciliation lease may inspect and settle
// recorded evidence, but never plan, stage, or start a new selection.
func (w PrivateWorkspace) OpenTimedPair(ctx context.Context, p Pair, recovery bool) (*PairLease, error) {
	return w.openProtectedPair(ctx, p, timedPairProfile, recovery)
}

// VerifyTimedPair checks the held descriptors and named binding without
// reading tentative selection or changing state. The caller excludes Close.
func (l *PairLease) VerifyTimedPair(ctx context.Context) error {
	return l.verifyProtectedPair(ctx, timedPairProfile)
}
