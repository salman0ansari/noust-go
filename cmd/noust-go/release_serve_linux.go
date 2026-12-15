// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"io"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/releasedaemon"
	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func serveLocalRelease(ctx context.Context, q releaseCheckRequest, out io.Writer) bool {
	approval := staticserve.Approval{
		Workspace: release.PrivateWorkspace{Root: q.root},
		Current:   q.current, SHA256: q.tree, IndexSHA256: q.index,
	}
	return releasedaemon.Run(ctx, approval, 3, out) == nil
}

func serveReloadLocalRelease(ctx context.Context, q releaseCheckRequest, out io.Writer) bool {
	approval := staticserve.Approval{
		Workspace: release.PrivateWorkspace{Root: q.root},
		Current:   q.current, SHA256: q.tree, IndexSHA256: q.index,
	}
	return releasedaemon.RunReload(ctx, approval, out) == nil
}
