// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux || (!amd64 && !arm64)

package backupgo

import "context"

func exportStatic(context.Context, string, Identity, []File, [2]string) (ExportReceipt, error) {
	return ExportReceipt{}, ErrExportUnsupported
}
