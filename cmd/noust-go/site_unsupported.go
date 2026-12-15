//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"io"
)

func selectedSite(context.Context, siteRequest) bool { return false }

func runSiteBinding(_ context.Context, _ []string, _, _, stderr io.Writer) int {
	io.WriteString(stderr, "Local site reviews require an ordinary Linux account.\n")
	return 1
}
