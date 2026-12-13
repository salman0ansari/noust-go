// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func stagedFixture(t *testing.T, w PrivateWorkspace, src Source) StageReceipt {
	t.Helper()
	ctx := context.Background()
	pin, err := w.Plan(ctx, src)
	must(t, err)
	r, err := w.StageReviewed(ctx, src, pin)
	must(t, err)
	if !validID(r.ID) || r.ExpectedCurrent != pin.ExpectedCurrent || r.SHA256 != pin.SHA256 ||
		r.IndexSHA256 != pin.IndexSHA256 || !digestRE.MatchString(r.Seal) || r.Seal == pin.Seal {
		t.Fatal("missing stage identity or independent purpose")
	}
	if _, err := w.StageReviewed(ctx, src, pin); !errors.Is(err, ErrPin) {
		t.Fatal("source approval could be replayed after a stage")
	}
	must(t, w.VerifyStage(ctx, r))
	encoded, err := json.Marshal(r)
	must(t, err)
	if string(encoded) != "{}" || strings.Contains(fmt.Sprintf("%+v %#v", r, r), r.Seal) {
		t.Fatal("ephemeral receipt exposed by default serialization")
	}
	return r
}

func TestQueuedStageActualIDAndRollback(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	firstStage := stagedFixture(t, w, src)
	empty, err := w.Inspect(ctx)
	if err != nil || empty != (Proof{}) {
		t.Fatal("staging made a selection")
	}
	if _, _, err := w.VerifiedIndex(ctx, firstStage.ID); err == nil {
		t.Fatal("unserved stage read")
	}
	if firstStage.ExpectedCurrent != "" {
		t.Fatal("first stage expected a selection")
	}
	writeIndex(t, src, "source changed after review")
	reopened := PrivateWorkspace{Root: w.Root}
	one, err := reopened.ActivateReviewed(ctx, firstStage)
	must(t, err)
	if one.Current != firstStage.ID || one.SHA256 != firstStage.SHA256 ||
		one.IndexSHA256 != firstStage.IndexSHA256 || !one.Changed {
		t.Fatal("wrong activation")
	}
	requireIndex(t, w, one, "first")
	writeIndex(t, src, "second")
	secondStage := stagedFixture(t, w, src)
	if secondStage.ExpectedCurrent != one.Current || secondStage.ID == firstStage.ID {
		t.Fatal("stale/reused ID")
	}
	if _, err := w.Rollback(ctx, one.Current, secondStage.ID); err == nil {
		t.Fatal("unserved rollback target")
	}
	requireIndex(t, w, one, "first")
	must(t, os.Remove(filepath.Join(src.Dir, "index.html")))
	two, err := w.ActivateReviewed(ctx, secondStage)
	must(t, err)
	if two.Current != secondStage.ID || two.Previous != firstStage.ID || !two.Changed {
		t.Fatal("wrong update")
	}
	requireIndex(t, w, two, "second")
	back, err := w.Rollback(ctx, two.Current, one.Current)
	must(t, err)
	requireIndex(t, w, back, "first")
	for _, r := range []StageReceipt{firstStage, secondStage} {
		if w.VerifyStage(ctx, r) == nil {
			t.Fatal("stale receipt re-admitted")
		}
		if _, err := w.ActivateReviewed(ctx, r); err == nil {
			t.Fatal("served receipt replayed after rollback")
		}
	}
	requireIndex(t, w, back, "first")
}

func TestQueuedStageIdentityAndFallback(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	one := publishFixture(t, w, src)
	writeIndex(t, src, "second")
	valid := stagedFixture(t, w, src)
	other, _ := workspaceFixture(t)
	if err := other.VerifyStage(ctx, valid); err == nil {
		t.Fatal("mixed root accepted")
	}
	if _, err := other.ActivateReviewed(ctx, valid); err == nil {
		t.Fatal("mixed root selected")
	}
	for _, edit := range []func(*StageReceipt){
		func(r *StageReceipt) { r.ID = "../PRIVATE" },
		func(r *StageReceipt) { r.ID = one.Current },
		func(r *StageReceipt) { r.ExpectedCurrent = "" },
		func(r *StageReceipt) { r.SHA256 = one.SHA256 },
		func(r *StageReceipt) { r.IndexSHA256 = one.IndexSHA256 },
		func(r *StageReceipt) { r.Seal = strings.Repeat("0", 64) },
	} {
		bad := valid
		edit(&bad)
		if err := w.VerifyStage(ctx, bad); !errors.Is(err, ErrSelection) {
			t.Fatal("edited receipt accepted")
		}
		if proof, err := w.ActivateReviewed(ctx, bad); !errors.Is(err, ErrSelection) || proof != (Proof{}) {
			t.Fatal("edited selection activated")
		}
	}
	for _, file := range []struct{ id, real, changed string }{{one.Current, "first", "other"}, {valid.ID, "second", "edited"}} {
		index := filepath.Join(w.Root, "releases", file.id, "index.html")
		must(t, os.WriteFile(index, []byte(file.changed), 0600))
		if w.VerifyStage(ctx, valid) == nil {
			t.Fatal("same-size change not detected before admission")
		}
		if _, err := w.ActivateReviewed(ctx, valid); err == nil {
			t.Fatal("same-size change not detected at switch")
		}
		must(t, os.WriteFile(index, []byte(file.real), 0600))
		requireIndex(t, w, one, "first")
	}
	// Extra inventory invalidates even a receipt for identical bytes and an
	// unchanged current. The second receipt cannot accidentally select the first ID.
	next := stagedFixture(t, w, src)
	if next.ID == valid.ID || next.SHA256 != valid.SHA256 {
		t.Fatal("expected identical content in a distinct stage")
	}
	if _, err := w.ActivateReviewed(ctx, valid); err == nil {
		t.Fatal("stale inventory selected")
	}
	requireIndex(t, w, one, "first")
	got, err := w.ActivateReviewed(ctx, next)
	must(t, err)
	if got.Current != next.ID {
		t.Fatal("wrong stage selected")
	}
}

func TestQueuedStageCancellationAndExclusiveSelection(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	pin, err := w.Plan(ctx, src)
	must(t, err)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.StageReviewed(stopped, src, pin); !errors.Is(err, context.Canceled) {
		t.Fatal("stage ignored cancellation")
	}
	wrong := pin
	wrong.IndexSHA256 = strings.Repeat("f", 64)
	if _, err := w.StageReviewed(ctx, src, wrong); !errors.Is(err, ErrPin) {
		t.Fatal("unapproved index staged")
	}
	writeIndex(t, src, "other")
	if _, err := w.StageReviewed(ctx, src, pin); !errors.Is(err, ErrPin) {
		t.Fatal("changed source staged")
	}
	writeIndex(t, src, "first")
	valid, err := w.StageReviewed(ctx, src, pin)
	must(t, err)
	if _, err := w.ActivateReviewed(stopped, valid); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled activation")
	}
	if err := w.VerifyStage(stopped, valid); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled verification")
	}
	held, err := w.open(ctx)
	must(t, err)
	_, err = w.ActivateReviewed(ctx, valid)
	held.close()
	if !errors.Is(err, ErrWorkspace) {
		t.Fatal("competing lease not refused")
	}
	var wg sync.WaitGroup
	done := make(chan Proof, 8)
	for i := 0; i < cap(done); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := w.ActivateReviewed(ctx, valid)
			if err == nil {
				done <- p
			} else if !errors.Is(err, ErrWorkspace) && !errors.Is(err, ErrSelection) {
				t.Error("unexpected refusal")
			}
		}()
	}
	wg.Wait()
	if len(done) != 1 {
		t.Fatalf("selection successes = %d, want 1", len(done))
	}
	requireIndex(t, w, <-done, "first")
}
