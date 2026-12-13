// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"context"
	"errors"
)

// ExportReceipt contains only the verified compressed pins and app counts.
// It excludes raw paths, content, member names and workspace identities.
type ExportReceipt struct {
	Artifact
	Plan
}

var (
	ErrExportConflict    = errors.New("private backup location is unsafe, occupied or busy")
	ErrExportUnsupported = errors.New("private backup export requires Linux amd64 or arm64 with atomic no-replace rename")
	ErrExportCleanup     = errors.New("unpublished backup residue requires inspection")
	ErrExportSync        = errors.New("backup committed but completion uncertain; inspect before retry")
)

// ExportStatic writes a new unsigned, unsealed archive from an owned,
// verified .test snapshot. The caller provides both protected workspace
// roots and immutable regular file streams, not an arbitrary live source.
// See EXPORT.md for the disposable output profile. On ErrExportSync the
// rename committed, but only Plan is returned; no compressed pins are issued.
func ExportStatic(ctx context.Context, dst string, app Identity, files []File, protectedRoots [2]string) (ExportReceipt, error) {
	return exportStatic(ctx, dst, app, files, protectedRoots)
}
