// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux || (!amd64 && !arm64)

package backupgo

import (
	"context"
	"io"
)

func stageStatic(context.Context, io.Reader, Expectation, string) (StageReceipt, error) {
	return StageReceipt{}, ErrStageUnsupported
}
