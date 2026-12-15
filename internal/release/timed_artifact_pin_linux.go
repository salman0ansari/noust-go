// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import "context"

// VerifyTimedArtifactPin is a read-only check against the already-held NRP5
// inventory, even while a known attempt is pending. It returns no receipt,
// does not consult or change current, and cannot enable stage or switch.
func (l *PairLease) VerifyTimedArtifactPin(ctx context.Context, id, tree, index string) error {
	if !ValidCheckPins(id, tree, index) || l.VerifyTimedPair(ctx) != nil ||
		!l.s.stageBytesMatch(ctx, id, tree, index) {
		return ErrSelection
	}
	return nil
}
