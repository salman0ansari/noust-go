// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux || (!amd64 && !arm64) || !cgo

package deliveryworker

import (
	"context"
	"io"
)

func runLocal(context.Context, configuration, io.Writer) error { return errBoundary }
