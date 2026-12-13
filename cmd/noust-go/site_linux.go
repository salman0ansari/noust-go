// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"

	"github.com/salman0ansari/noust-go/internal/release"
)

// Inspect opens an existing, marked, ordinary-user-owned private workspace.
// It checks the selection receipt, full tree and root index under its lock.
// No index bytes, path, release seal or private identity go into the report.
func selectedSite(ctx context.Context, req siteRequest) bool {
	w := release.PrivateWorkspace{Root: req.root}
	proof, err := w.Inspect(ctx)
	return err == nil && proof.Current == req.facts.ReleaseID && proof.SHA256 == req.tree &&
		proof.IndexSHA256 == req.index && proof.IndexBytes > 0 && proof.Bytes >= proof.IndexBytes
}
