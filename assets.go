// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package noustgo embeds the same committed console distribution as the Python server.
// The licenses and the upstream source for it remain under static/ and panel/.
package noustgo

import (
	"embed"
	"io/fs"
)

//go:embed all:src/noust/web/static
var distribution embed.FS

// Assets gives the HTTP layer access to the distribution only, never the host filesystem.
func Assets() fs.FS {
	assets, err := fs.Sub(distribution, "src/noust/web/static")
	if err != nil {
		panic(err)
	} // build-time invariant
	return assets
}
