// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func freezeTestParent(t *testing.T) string {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("freeze workspace requires an ordinary owner")
	}
	dir, err := os.MkdirTemp("/tmp", "noust-freeze-workspace-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func freezeTestIdentity() Pair {
	return Pair{Generation: strings.Repeat("1", 64), Scope: strings.Repeat("2", 64)}
}

func freezeTestSeed(t *testing.T, w PrivateWorkspace) Pair {
	t.Helper()
	p := freezeTestIdentity()
	peer, err := w.SeedFreezePair(context.Background(), p)
	must(t, err)
	p.Workspace, p.Ledger = peer, strings.Repeat("3", 64)
	return p
}

func refuseFreezeOpen(t *testing.T, w PrivateWorkspace, p Pair, pending bool) {
	t.Helper()
	l, err := w.OpenFreezePair(context.Background(), p, pending)
	if l != nil || !errors.Is(err, ErrWorkspace) {
		t.Fatal("unverified freeze workspace returned a lease")
	}
}

func TestFreezePairRequiresExactFreshPeer(t *testing.T) {
	ctx := context.Background()
	w := PrivateWorkspace{Root: filepath.Join(freezeTestParent(t), "release")}
	p := freezeTestSeed(t, w)
	refuseFreezeOpen(t, w, p, true)
	mark, err := os.ReadFile(filepath.Join(w.Root, pairedRootMarker))
	must(t, err)
	if !strings.HasPrefix(string(mark), "NRP4 freeze-paired ") || len(mark) == 65 {
		t.Fatal("expected a new profile under the reserved marker name")
	}
	wrong := p
	wrong.Workspace = strings.Repeat("4", 64)
	if w.SealFreezePair(ctx, wrong) == nil {
		t.Fatal("bound a foreign workspace")
	}
	must(t, w.SealFreezePair(ctx, p))
	if w.SealFreezePair(ctx, p) == nil {
		t.Fatal("resealed a bound workspace")
	}
	for i := 0; i < 4; i++ {
		bad := p
		fields := []*string{&bad.Generation, &bad.Scope, &bad.Workspace, &bad.Ledger}
		*fields[i] = strings.Repeat("5", 64)
		refuseFreezeOpen(t, w, bad, false)
		refuseFreezeOpen(t, w, bad, true)
	}
	if _, err := w.OpenPair(ctx, p, true); err == nil || w.ValidateProtectedPair(ctx, p) == nil ||
		w.WithProtectedPolicyPair(ctx, p, func() error { return nil }) == nil {
		t.Fatal("legacy or inert profile accepted an executable freeze workspace")
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("standalone recovery admitted a paired workspace")
	}
	l, err := w.OpenFreezePair(ctx, p, false)
	must(t, err)
	defer l.Close()
	must(t, l.VerifyFreezePair(ctx))
	must(t, l.Clean(ctx))
	if got, err := l.Inspect(ctx); err != nil || got != (Proof{}) {
		t.Fatal("fresh fixture was not empty")
	}
	refuseFreezeOpen(t, w, p, true) // exclusive lease
}

func TestFreezePairRejectsOlderProfiles(t *testing.T) {
	ctx := context.Background()
	for _, label := range []string{"paired-v2", "identity-only", "policy-only"} {
		t.Run(label, func(t *testing.T) {
			w := PrivateWorkspace{Root: filepath.Join(freezeTestParent(t), "release")}
			seed, seal := w.SeedPair, w.SealPair
			switch label {
			case "identity-only":
				seed, seal = w.SeedProtectedPair, w.SealProtectedPair
			case "policy-only":
				seed, seal = w.SeedProtectedPolicyPair, w.SealProtectedPolicyPair
			}
			p := freezeTestIdentity()
			peer, err := seed(ctx, p)
			must(t, err)
			p.Workspace, p.Ledger = peer, strings.Repeat("3", 64)
			if w.SealFreezePair(ctx, p) == nil {
				t.Fatal("sealed an existing unbound older profile")
			}
			must(t, seal(ctx, p))
			refuseFreezeOpen(t, w, p, true)
			if _, err := w.SeedFreezePair(ctx, freezeTestIdentity()); err == nil {
				t.Fatal("adopted an existing profile")
			}
			switch label {
			case "identity-only":
				must(t, w.ValidateProtectedPair(ctx, p))
			case "policy-only":
				must(t, w.WithProtectedPolicyPair(ctx, p, func() error { return nil }))
			default:
				l, err := w.OpenPair(ctx, p, false)
				must(t, err)
				defer l.Close()
				must(t, l.Clean(ctx))
				if l.VerifyFreezePair(ctx) == nil {
					t.Fatal("legacy lease verified as a freeze pair")
				}
			}
		})
	}
}

func TestFreezePairChecksBothParentFamiliesBeforeWrite(t *testing.T) {
	for _, reserved := range []string{marker, pairedRootMarker, ".noust-static-job-lab-v1", ".noust-static-job-lab-v2"} {
		t.Run(reserved, func(t *testing.T) {
			parent := freezeTestParent(t)
			must(t, os.WriteFile(filepath.Join(parent, reserved), []byte("reserved"), 0600))
			must(t, os.Mkdir(filepath.Join(parent, "inner"), 0700))
			w := PrivateWorkspace{Root: filepath.Join(parent, "inner", "release")}
			if _, err := w.SeedFreezePair(context.Background(), freezeTestIdentity()); err == nil {
				t.Fatal("nested fixture unexpectedly allowed")
			}
			if _, err := os.Lstat(w.Root); !os.IsNotExist(err) {
				t.Fatal("refusal left a partial root")
			}
		})
	}
}

func TestFreezePairHeldLeaseRechecksDirectoryAndSeal(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"root", "releases", "served", pairedRootMarker, pairingName} {
		t.Run(name, func(t *testing.T) {
			w := PrivateWorkspace{Root: filepath.Join(freezeTestParent(t), "release")}
			p := freezeTestSeed(t, w)
			must(t, w.SealFreezePair(ctx, p))
			l, err := w.OpenFreezePair(ctx, p, false)
			must(t, err)
			defer l.Close()
			path := w.Root
			if name != "root" {
				path = filepath.Join(w.Root, name)
			}
			must(t, os.Rename(path, path+"-old"))
			if name == pairingName || name == pairedRootMarker {
				must(t, os.WriteFile(path, []byte("unrelated"), 0600))
			} else {
				must(t, os.Mkdir(path, 0700))
			}
			if l.VerifyFreezePair(ctx) == nil {
				t.Fatal("policy verification accepted a replaced path")
			}
			if _, err := l.Inspect(ctx); err == nil {
				t.Fatal("lease silently followed a replaced path")
			}
		})
	}
}

// Exercise the filesystem side of the coordinator contract only. The
// synthetic binding here is not a queue approval or an enforcement proof.
func TestFreezePairSwitchAndReconcile(t *testing.T) {
	ctx := context.Background()
	base := freezeTestParent(t)
	w := PrivateWorkspace{Root: filepath.Join(base, "release")}
	src := Source{Dir: filepath.Join(base, "dist")}
	must(t, os.Mkdir(src.Dir, 0700))
	p := freezeTestSeed(t, w)
	must(t, w.SealFreezePair(ctx, p))
	var first, current Proof
	for _, value := range []string{"a", "b", "c"} {
		writeIndex(t, src, value)
		l, err := w.OpenFreezePair(ctx, p, false)
		must(t, err)
		pin, err := l.Plan(ctx, src)
		must(t, err)
		r, err := l.StageReviewed(ctx, src, pin)
		must(t, err)
		must(t, l.VerifyStage(ctx, r))
		sw := PairSwitch{Before: current.Current, BeforeTree: current.SHA256, BeforeIndex: current.IndexSHA256,
			Target: r.ID, TargetTree: r.SHA256, TargetIndex: r.IndexSHA256}
		must(t, l.CheckSwitch(ctx, sw))
		sw.Binding = strings.Repeat(value, 64)
		run, cancel := context.WithCancel(ctx)
		result, err := l.Switch(run, sw, func(phase string) {
			if value == "c" && phase == "switched" {
				cancel()
			}
		})
		cancel()
		if value == "c" {
			if !errors.Is(err, ErrSwitch) {
				t.Fatal("interrupted update reported success")
			}
		} else {
			must(t, err)
		}
		must(t, l.VerifyFreezePair(ctx))
		l.Close()
		refuseFreezeOpen(t, w, p, false)
		recovery, err := w.OpenFreezePair(ctx, p, true)
		must(t, err)
		foreign := sw
		foreign.Binding = strings.Repeat("f", 64)
		if _, _, err := recovery.Reconcile(ctx, foreign, ""); err == nil {
			t.Fatal("foreign recovery attempt accepted")
		}
		outcome, proof, err := recovery.Reconcile(ctx, sw, "")
		must(t, err)
		if value == "c" {
			if outcome != "failed" || proof != (Proof{}) {
				t.Fatal("interrupted update was not rolled back to the prior selection")
			}
		} else {
			if outcome != "completed" || result != proof || proof.Current != r.ID || proof.Previous != current.Current {
				t.Fatal("committed release did not survive reopen")
			}
			if value == "a" {
				first = proof
			}
			current = proof
		}
		must(t, recovery.Ack(ctx, sw, outcome))
		must(t, recovery.Clean(ctx))
		recovery.Close()
	}
	l, err := w.OpenFreezePair(ctx, p, false)
	must(t, err)
	defer l.Close()
	body, selected, err := l.VerifiedIndex(ctx, current.Current)
	must(t, err)
	if string(body) != "b" || selected.SHA256 != current.SHA256 {
		t.Fatal("wrong release selected after interrupted update")
	}
	rollback := PairSwitch{
		Before: current.Current, BeforeTree: current.SHA256, BeforeIndex: current.IndexSHA256,
		Target: first.Current, TargetTree: first.SHA256, TargetIndex: first.IndexSHA256, TargetServed: true,
	}
	if l.CheckSwitch(ctx, rollback) == nil {
		t.Fatal("rollback must be separate from protected deploy/update")
	}
	rollback.Binding = strings.Repeat("f", 64)
	if _, _, err := l.Reconcile(ctx, rollback, ""); err == nil {
		t.Fatal("protected recovery admitted a rollback attempt")
	}
}
