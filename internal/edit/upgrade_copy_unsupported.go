//go:build !linux || (!amd64 && !arm64)

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"fmt"
	"io"
)

func upgradeCopyCLI(_ context.Context, _, _, _ string, _ bool, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "Upgrade-copy requires an ordinary Linux amd64 or arm64 account.")
	return 1
}
