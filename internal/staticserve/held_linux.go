// SPDX-License-Identifier: AGPL-3.0-or-later

package staticserve

import (
	"context"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/salman0ansari/noust-go/internal/release"
)

// Generation is only public selection metadata, not an access grant.
type Generation struct {
	Number uint64
	release.Proof
}

type captured struct {
	status Generation
	body   []byte
}

// HeldPreview serves the last explicitly accepted revision. A request
// retains one immutable capture to completion, even during a handoff. The
// caller must use a dedicated bounded listener, never a shared HTTP mux.
type HeldPreview struct {
	auth    *Preview
	root    release.PrivateWorkspace
	anchor  release.IndexAnchor
	slot    atomic.Pointer[captured]
	replace sync.Mutex
}

func (*HeldPreview) String() string     { return "[private captured static preview]" }
func (h *HeldPreview) GoString() string { return h.String() }

// NewHeld captures the first leased selection; it does not permit this
// mode on any public/IPv6 endpoint or on any paired workspace.
func NewHeld(ctx context.Context, a Approval, endpoint netip.AddrPort) (*HeldPreview, error) {
	if ctx == nil || ctx.Err() != nil || endpoint.Port() < 1024 ||
		endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
		return nil, ErrApproval
	}
	auth, err := newPreview(a, endpoint, nil)
	if err != nil {
		return nil, err
	}
	h := &HeldPreview{auth: auth, root: a.Workspace}
	err = h.root.WithHeldIndex(ctx, a.Current, a.SHA256, a.IndexSHA256, release.IndexAnchor{},
		func(id release.IndexAnchor, proof release.Proof, body []byte) bool {
			h.anchor = id
			h.slot.Store(&captured{status: Generation{Proof: proof}, body: body})
			return true
		})
	if err != nil {
		_ = auth.Close()
		return nil, ErrApproval
	}
	return h, nil
}

func (h *HeldPreview) Authorize(r *http.Request) error { return h.auth.Authorize(r) }
func (h *HeldPreview) Close() error                    { return h.auth.Close() }
func (h *HeldPreview) Status() Generation              { return h.slot.Load().status }

// Handoff is called only by the trusted serialized supervisor input. A
// valid but refused selection leaves the old capture and generation intact.
func (h *HeldPreview) Handoff(ctx context.Context, expected uint64, expectedCurrent, current, tree, index string) (Generation, bool) {
	if !h.replace.TryLock() {
		return h.Status(), false
	}
	defer h.replace.Unlock()
	before := h.slot.Load()
	if ctx == nil || ctx.Err() != nil || h.auth.state.closed.Load() || expected != before.status.Number ||
		expected == math.MaxUint64 || expectedCurrent != before.status.Current || current == expectedCurrent {
		return before.status, false
	}
	err := h.root.WithHeldIndex(ctx, current, tree, index, h.anchor,
		func(_ release.IndexAnchor, proof release.Proof, body []byte) bool {
			if ctx.Err() != nil || h.auth.state.closed.Load() {
				return false
			}
			return h.slot.CompareAndSwap(before, &captured{
				status: Generation{Number: expected + 1, Proof: proof}, body: body,
			})
		})
	return h.Status(), err == nil
}

func (h *HeldPreview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers(w)
	if !h.auth.state.accepts(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	revision := h.slot.Load()
	w.Header().Set("X-Noust-Generation", strconv.FormatUint(revision.status.Number, 10))
	writeIndex(w, r, revision.status.Proof, revision.body)
}
