// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func workspaceFixture(t *testing.T) (PrivateWorkspace, Source) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("private fixture requires an ordinary user")
	}
	base := t.TempDir()
	w := PrivateWorkspace{Root: filepath.Join(base, "app")}
	src := Source{Dir: filepath.Join(base, "dist"), Commit: "abcdef123"}
	must(t, os.Mkdir(src.Dir, 0700))
	writeIndex(t, src, "first")
	must(t, w.Init(context.Background()))
	return w, src
}

func writeIndex(t *testing.T, src Source, data string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(src.Dir, "index.html"), []byte(data), 0600))
}

func publishFixture(t *testing.T, w PrivateWorkspace, src Source) Proof {
	t.Helper()
	ctx := context.Background()
	pin, err := w.Plan(ctx, src)
	must(t, err)
	p, err := w.Publish(ctx, src, pin)
	must(t, err)
	if !p.Changed || !validID(p.Current) || p.Previous != pin.ExpectedCurrent ||
		p.SHA256 != pin.SHA256 || p.IndexSHA256 != pin.IndexSHA256 {
		t.Fatalf("unexpected activation proof: %+v", p)
	}
	return p
}

func requireIndex(t *testing.T, w PrivateWorkspace, p Proof, data string) {
	t.Helper()
	ctx := context.Background()
	// Never reuse the previous operation's store or rely on the source.
	reopened := PrivateWorkspace{Root: w.Root}
	body, read, err := reopened.VerifiedIndex(ctx, p.Current)
	must(t, err)
	p.Changed, p.Previous = false, ""
	sum := sha256.Sum256([]byte(data))
	if string(body) != data || read != p || read.IndexSHA256 != hex.EncodeToString(sum[:]) || read.IndexBytes != int64(len(data)) {
		t.Fatalf("unexpected verified index metadata: %+v", read)
	}
	body[0] ^= 1
	current, err := reopened.Inspect(ctx)
	must(t, err)
	if current != p {
		t.Fatalf("changed after read: %+v", current)
	}
}

func TestWorkspaceRestartAndRollback(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	empty, err := w.Inspect(ctx)
	must(t, err)
	if empty != (Proof{}) {
		t.Fatal("new workspace is not empty")
	}
	if b, _, err := w.VerifiedIndex(ctx, ""); !errors.Is(err, ErrSelection) || b != nil {
		t.Fatal("unselected workspace exposed an index")
	}
	pin, err := w.Plan(ctx, src)
	must(t, err)
	if pin.SHA256 != "30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18" || pin.ExpectedCurrent != "" {
		t.Fatal("did not pin exact first tree")
	}
	first, err := w.Publish(ctx, src, pin)
	must(t, err)
	if first.Bytes != 5 || !first.Changed || first.Previous != "" || !strings.Contains(first.Current, "-abcdef1") {
		t.Fatalf("first: %+v", first)
	}
	requireIndex(t, w, first, "first")
	writeIndex(t, src, "second")
	second := publishFixture(t, w, src)
	if second.Previous != first.Current {
		t.Fatal("previous selection not linked")
	}
	writeIndex(t, src, "source has now changed")
	requireIndex(t, w, second, "second")
	if b, _, err := w.VerifiedIndex(ctx, first.Current); !errors.Is(err, ErrSelection) || b != nil {
		t.Fatal("old ID exposed unsought content")
	}
	for _, pair := range [][2]string{
		{"", first.Current}, {first.Current, first.Current}, {second.Current, second.Current},
		{second.Current, ""}, {second.Current, "../other"}, {second.Current, "20000101-000000-nogit"},
	} {
		if _, err := w.Rollback(ctx, pair[0], pair[1]); !errors.Is(err, ErrSelection) {
			t.Fatalf("rollback accepted invalid pair: %q", pair)
		}
	}
	recovered, err := w.Rollback(ctx, second.Current, first.Current)
	must(t, err)
	if !recovered.Changed || recovered.Current != first.Current || recovered.Previous != second.Current {
		t.Fatalf("rollback: %+v", recovered)
	}
	requireIndex(t, w, first, "first")
	if _, err := w.Rollback(ctx, first.Current, second.Current); !errors.Is(err, ErrSelection) {
		t.Fatal("forward promotion via rollback")
	}
}

func TestWorkspacePinScopeAndReplay(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	pin, err := w.Plan(ctx, src)
	must(t, err)
	other, otherSrc := workspaceFixture(t)
	wrongCommit := Source{Dir: src.Dir, Commit: "aaaaaaa"}
	if _, err := other.Publish(ctx, src, pin); !errors.Is(err, ErrPin) {
		t.Fatal("pin accepted in another root")
	}
	for _, changed := range []Source{wrongCommit, otherSrc, {Dir: w.Root}, {Dir: src.Dir, Commit: "bad"}} {
		if _, err := w.Publish(ctx, changed, pin); !errors.Is(err, ErrPin) {
			t.Fatal("pin accepted for another source or label")
		}
	}
	for _, mutate := range []func(*Pin){
		func(p *Pin) { p.SHA256 = strings.Repeat("f", 64) },
		func(p *Pin) { p.IndexSHA256 = strings.Repeat("0", 64) },
		func(p *Pin) { p.Seal = strings.Repeat("1", 64) },
		func(p *Pin) { p.ExpectedCurrent = "20000101-000000-nogit" },
	} {
		forged := pin
		mutate(&forged)
		if _, err := w.Publish(ctx, src, forged); !errors.Is(err, ErrPin) {
			t.Fatal("forged pin accepted")
		}
	}
	writeIndex(t, src, "other")
	if _, err := w.Publish(ctx, src, pin); !errors.Is(err, ErrPin) {
		t.Fatal("same-length source change accepted")
	}
	writeIndex(t, src, "first")
	if releases := (fixture{w.Root, src.Dir}).status(t).Releases; len(releases) != 0 {
		t.Fatal("unapproved stages exist")
	}
	first := publishFixture(t, w, src)
	if _, err := w.Publish(ctx, src, pin); !errors.Is(err, ErrPin) {
		t.Fatal("pin replay succeeded")
	}
	// Selection returns to the earlier id. The stage set has nevertheless
	// changed, so a plan taken before the intervening publication is stale.
	stale, err := w.Plan(ctx, src)
	must(t, err)
	writeIndex(t, src, "second")
	second := publishFixture(t, w, src)
	_, err = w.Rollback(ctx, second.Current, first.Current)
	must(t, err)
	writeIndex(t, src, "first")
	if _, err := w.Publish(ctx, src, stale); !errors.Is(err, ErrPin) {
		t.Fatal("old inventory accepted")
	}
	requireIndex(t, w, first, "first")
}

func TestWorkspaceGateFailure(t *testing.T) {
	ctx := context.Background()
	for _, initial := range []bool{true, false} {
		w, src := workspaceFixture(t)
		var previous Proof
		if !initial {
			previous = publishFixture(t, w, src)
		}
		writeIndex(t, src, "failed candidate")
		pin, err := w.Plan(ctx, src)
		must(t, err)
		// Simulate a different index being observed during the plan read,
		// using package-private signing only in this fault-injection test.
		pin.IndexSHA256 = strings.Repeat("0", 64)
		s, err := openStore(w.Root)
		must(t, err)
		pin.Seal = s.planSeal(w, src, pin)
		s.close()
		if p, err := w.Publish(ctx, src, pin); !errors.Is(err, ErrSwitch) || p != (Proof{}) {
			t.Fatalf("failed index accepted: %+v %v", p, err)
		}
		inv := (fixture{w.Root, src.Dir}).status(t)
		if len(inv.Releases) == 0 || inv.Releases[0].Served || inv.Current != previous.Current {
			t.Fatal("bad gate recorded success or lost previous selection")
		}
		if !initial {
			requireIndex(t, w, previous, "first")
		}
		writeIndex(t, src, "next")
		next := publishFixture(t, w, src)
		if _, err := w.Rollback(ctx, next.Current, inv.Releases[0].ID); !errors.Is(err, ErrSelection) {
			t.Fatal("unserved rollback target accepted")
		}
		requireIndex(t, w, next, "next")
	}
}

func TestWorkspaceCancellationAndSerialization(t *testing.T) {
	w, src := workspaceFixture(t)
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.Init(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal("init ignored cancellation")
	}
	pin, err := w.Plan(ctx, src)
	must(t, err)
	if _, err := w.Publish(canceled, src, pin); !errors.Is(err, context.Canceled) {
		t.Fatal("publish ignored cancellation")
	}
	locked, err := openStore(w.Root)
	must(t, err)
	if _, err := w.Publish(ctx, src, pin); !errors.Is(err, ErrWorkspace) {
		t.Fatal("ignored existing lease")
	}
	if _, err := w.Inspect(ctx); !errors.Is(err, ErrWorkspace) {
		t.Fatal("read through lease")
	}
	locked.close()

	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := w.Publish(ctx, src, pin)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrWorkspace) && !errors.Is(err, ErrPin) {
			t.Fatalf("unexpected race outcome: %v", err)
		}
	}
	if wins != 1 || len((fixture{w.Root, src.Dir}).status(t).Releases) != 1 {
		t.Fatalf("one pin got %d successful publications", wins)
	}
}

func TestWorkspaceBoundaryAndCorruption(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	if err := w.Init(ctx); !errors.Is(err, ErrWorkspace) {
		t.Fatal("adopted existing root")
	}
	for _, path := range []string{"/", "relative", src.Dir, w.Root + "/", w.Root + "/releases"} {
		if _, err := (PrivateWorkspace{Root: path}).Inspect(ctx); !errors.Is(err, ErrWorkspace) {
			t.Fatal("accepted unmanaged workspace")
		}
	}
	alias := filepath.Join(filepath.Dir(w.Root), "untrusted-name")
	must(t, os.Symlink(src.Dir, alias))
	for _, source := range []Source{{Dir: alias}, {Dir: w.Root}, {Dir: src.Dir, Commit: "x"}, {Dir: "relative"}} {
		if _, err := w.Plan(ctx, source); err != ErrPin {
			t.Fatalf("source rejection leaked details or succeeded: %v", err)
		}
	}
	must(t, os.WriteFile(filepath.Join(src.Dir, "style.css"), []byte("a{}"), 0600))
	first := publishFixture(t, w, src)
	writeIndex(t, src, "second")
	pin, err := w.Plan(ctx, src)
	must(t, err)
	// A changed non-index file must block reads too.
	dir := filepath.Join(w.Root, "releases", first.Current)
	must(t, os.WriteFile(filepath.Join(dir, "style.css"), []byte("b{}"), 0600))
	if b, p, err := w.VerifiedIndex(ctx, first.Current); err != ErrWorkspace || b != nil || p != (Proof{}) {
		t.Fatal("exposed content despite corrupted release")
	}
	if _, err := w.Publish(ctx, src, pin); err != ErrWorkspace {
		t.Fatal("unverified fallback allowed")
	}
	must(t, os.WriteFile(filepath.Join(dir, "style.css"), []byte("a{}"), 0600))
	must(t, os.Remove(filepath.Join(dir, "index.html")))
	must(t, os.Symlink(filepath.Join(src.Dir, "index.html"), filepath.Join(dir, "index.html")))
	if b, _, err := w.VerifiedIndex(ctx, first.Current); err != ErrWorkspace || b != nil {
		t.Fatal("followed index symlink")
	}
}

func TestWorkspaceIndexDoesNotTrustEarlierScan(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	first := publishFixture(t, w, src)
	s, err := openStore(w.Root)
	must(t, err)
	defer s.close()
	a, err := s.verify(ctx, first.Current)
	must(t, err)
	// Simulate a same-length change after verification, before the GET.
	path := filepath.Join(w.Root, "releases", first.Current, "index.html")
	must(t, os.WriteFile(path, []byte("other"), 0600))
	if b, proof, err := s.indexGET(ctx, first.Current, a); err != ErrSelection || b != nil || proof != (Proof{}) {
		t.Fatal("a stale scan released unverified bytes")
	}
}
