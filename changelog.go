// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package noustgo

import _ "embed"

//go:embed src/noust/changelog.json
var upstreamChangelog string

// Changelog returns an independent copy of the packaged upstream Noust
// release history, not a list of builds of the Go viewer.
func Changelog() []byte { return []byte(upstreamChangelog) }
