// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"context"
	"errors"
	"io"
)

// StageReceipt describes the verified, closed docroot, not a running service.
// ReleaseSHA256 uses the release plan's content framing, not the tar digest.
type StageReceipt struct {
	Plan
	ReleaseSHA256 string `json:"release_sha256"`
	IndexBytes    int64  `json:"index_bytes"`
}

var (
	ErrStageUnsupported = errors.New("private static staging requires Linux amd64 or arm64 with atomic no-replace rename")
	ErrStageConflict    = errors.New("staging location is unsafe, occupied or busy")
	ErrStageChanged     = errors.New("private stage changed during verification")
	ErrStageCleanup     = errors.New("unpublished staging residue requires inspection")
	ErrStageSync        = errors.New("stage committed but directory sync failed; inspect before retry")
)

// StageStatic materializes only a verified static tree in a NEW disposable
// /tmp/.../noust-restore-<nonce>/site. It never replaces data, publishes a
// service or activates a release. The caller provides an empty private parent
// and must keep exclusive control of it. See STAGING.md for the exact profile.
// Only ErrStageSync returns a receipt alongside an error: the rename committed.
func StageStatic(ctx context.Context, src io.Reader, want Expectation, dst string) (StageReceipt, error) {
	return stageStatic(ctx, src, want, dst)
}
