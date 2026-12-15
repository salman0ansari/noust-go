// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHeldIndexLeaseAndBounds(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	first := publishFixture(t, w, src)
	entered := make(chan IndexAnchor, 1)
	resume := make(chan struct{})
	resumed := false
	defer func() {
		if !resumed {
			close(resume)
		}
	}()
	finished := make(chan error, 1)
	go func() {
		finished <- w.WithHeldIndex(ctx, first.Current, first.SHA256, first.IndexSHA256, IndexAnchor{},
			func(a IndexAnchor, p Proof, body []byte) bool {
				if string(body) != "first" || p.IndexBytes != 5 {
					return false
				}
				entered <- a
				<-resume
				return true
			})
	}()
	var anchor IndexAnchor
	select {
	case anchor = <-entered:
	case err := <-finished:
		t.Fatalf("lease never captured: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("lease stalled")
	}
	if _, err := w.Inspect(ctx); err == nil {
		t.Fatal("capture callback did not hold ordinary release lock")
	}
	close(resume)
	resumed = true
	select {
	case err := <-finished:
		must(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("lease did not release old lock")
	}
	requireIndex(t, w, first, "first")

	other, otherSource := workspaceFixture(t)
	foreign := publishFixture(t, other, otherSource)
	writeIndex(t, src, strings.Repeat("a", maxHeldIndex+1))
	large := publishFixture(t, w, src)
	refuse := func(root PrivateWorkspace, p Proof, index string) {
		t.Helper()
		called := false
		if err := root.WithHeldIndex(ctx, p.Current, p.SHA256, index, anchor,
			func(IndexAnchor, Proof, []byte) bool { called = true; return true }); err == nil || called {
			t.Fatal("lease exposed unapproved bytes or accepted an oversized capture")
		}
	}
	refuse(other, foreign, foreign.IndexSHA256)
	refuse(w, large, large.IndexSHA256)
	refuse(w, first, first.IndexSHA256)
	_, err := w.Rollback(ctx, large.Current, first.Current)
	must(t, err)
	refuse(w, first, strings.Repeat("0", 64))
	must(t, w.WithHeldIndex(ctx, first.Current, first.SHA256, first.IndexSHA256, anchor,
		func(a IndexAnchor, p Proof, body []byte) bool {
			return a == anchor && p.Current == first.Current && string(body) == "first"
		}))
}
