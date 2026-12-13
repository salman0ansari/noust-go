// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/releasepreview"
	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func checkDelivery(ctx context.Context, q releaseCheckRequest) (releaseCheckReceipt, bool) {
	method, verb := releasepreview.Get, http.MethodGet
	if q.head {
		method, verb = releasepreview.Head, http.MethodHead
	}
	a := staticserve.Approval{
		Workspace: release.PrivateWorkspace{Root: q.root},
		Current:   q.current, SHA256: q.tree, IndexSHA256: q.index,
	}
	// Never turn an arbitrary caller string into a socket address. Fetch
	// rechecks the selected tree, validates framing and rehashes GET bytes.
	r, err := releasepreview.Fetch(ctx, a, netip.MustParseAddrPort("127.0.0.1:0"), method)
	defer clear(r.Data)
	if err != nil || r.Current != a.Current || r.SHA256 != a.SHA256 || r.IndexSHA256 != a.IndexSHA256 ||
		r.IndexBytes <= 0 || (q.head && r.Data != nil) || (!q.head && int64(len(r.Data)) != r.IndexBytes) {
		return releaseCheckReceipt{}, false
	}
	return releaseCheckReceipt{
		LocalOnly: true, Method: verb, Current: r.Current,
		SHA256: r.SHA256, IndexSHA256: r.IndexSHA256, IndexBytes: r.IndexBytes,
	}, true
}
