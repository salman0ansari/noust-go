// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTimedPairFenceAndReconciliationLease(t *testing.T) {
	ctx := context.Background()
	base := freezeTestParent(t)
	w := PrivateWorkspace{Root: filepath.Join(base, "timed")}
	p := freezeTestIdentity()
	id, err := w.SeedTimedPair(ctx, p)
	must(t, err)
	p.Workspace, p.Ledger = id, strings.Repeat("3", 64)
	if l, err := w.OpenTimedPair(ctx, p, true); l != nil || !errors.Is(err, ErrWorkspace) {
		t.Fatal("unsealed timed peer opened")
	}
	must(t, w.SealTimedPair(ctx, p))
	marker, err := os.ReadFile(filepath.Join(w.Root, pairedRootMarker))
	must(t, err)
	if !strings.HasPrefix(string(marker), "NRP5 timed-paired ") || len(marker) == 65 {
		t.Fatal("timed peer marker was not version fenced")
	}
	refuseFreezeOpen(t, w, p, true)
	if old, err := w.OpenPair(ctx, p, true); old != nil || err == nil {
		t.Fatal("legacy paired opener interpreted timed root")
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("standalone recovery interpreted timed root")
	}
	wrong := p
	wrong.Ledger = strings.Repeat("4", 64)
	if l, err := w.OpenTimedPair(ctx, wrong, true); l != nil || !errors.Is(err, ErrWorkspace) {
		t.Fatal("timed recovery accepted a different ledger")
	}
	legacy := PrivateWorkspace{Root: filepath.Join(base, "freeze")}
	old := freezeTestSeed(t, legacy)
	must(t, legacy.SealFreezePair(ctx, old))
	if l, err := legacy.OpenTimedPair(ctx, old, true); l != nil || !errors.Is(err, ErrWorkspace) {
		t.Fatal("timed recovery interpreted the NRP4 format")
	}

	src := Source{Dir: filepath.Join(base, "static"), Commit: "1234567"}
	must(t, os.Mkdir(src.Dir, 0700))
	writeIndex(t, src, "disposable timed sample")
	live, err := w.OpenTimedPair(ctx, p, false)
	must(t, err)
	must(t, live.VerifyTimedPair(ctx))
	if live.VerifyFreezePair(ctx) == nil {
		t.Fatal("a timed lease verified as NRP4")
	}
	plan, err := live.Plan(ctx, src)
	must(t, err)
	r, err := live.StageReviewed(ctx, src, plan)
	must(t, err)
	newPlan, err := live.Plan(ctx, src)
	must(t, err)
	switching := PairSwitch{Target: r.ID, TargetTree: r.SHA256, TargetIndex: r.IndexSHA256}
	must(t, live.CheckSwitch(ctx, switching))
	must(t, live.VerifyStage(ctx, r))
	live.Close()

	recovery, err := w.OpenTimedPair(ctx, p, true)
	must(t, err)
	defer recovery.Close()
	must(t, recovery.Clean(ctx))
	if _, err := recovery.Plan(ctx, src); !errors.Is(err, ErrWorkspace) {
		t.Fatal("recovery made a fresh plan")
	}
	if _, err := recovery.StageReviewed(ctx, src, newPlan); !errors.Is(err, ErrWorkspace) {
		t.Fatal("recovery accepted a valid live plan")
	}
	if recovery.VerifyStage(ctx, r) == nil || recovery.CheckSwitch(ctx, switching) == nil {
		t.Fatal("recovery verified a new selection")
	}
	switching.Binding = strings.Repeat("5", 64)
	if _, err := recovery.Switch(ctx, switching, nil); !errors.Is(err, ErrSelection) {
		t.Fatal("recovery started a fresh switch")
	}
	releases, err := os.ReadDir(filepath.Join(w.Root, "releases"))
	must(t, err)
	got, err := recovery.Inspect(ctx)
	must(t, err)
	if got != (Proof{}) || len(releases) != 1 || releases[0].Name() != r.ID {
		t.Fatal("recovery changed inventory or selected the staged sample")
	}
}
