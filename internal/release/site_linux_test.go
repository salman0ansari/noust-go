// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func siteBinding(p Proof) SiteBinding {
	return SiteBinding{
		Domain: "sample.test", Team: "demo", Project: "sample", Environment: "prod",
		InventorySHA256: strings.Repeat("a", 64), InventoryIdentity: strings.Repeat("b", 64),
		Current: p.Current, SHA256: p.SHA256, IndexSHA256: p.IndexSHA256,
	}
}

func TestSiteSealVector(t *testing.T) {
	// Fixed synthetic inputs, including the MAC key 00 01 ... 1f. Pin the
	// v1 field order, byte framing and domain independently of live inodes.
	w := PrivateWorkspace{Root: "/private/synthetic"}
	b := siteBinding(Proof{Current: "20261213-113000-nogit", SHA256: strings.Repeat("c", 64), IndexSHA256: strings.Repeat("d", 64)})
	s := store{key: make([]byte, 32)}
	for i := range s.key {
		s.key[i] = byte(i)
	}
	s.Releases = []record{{ID: b.Current, SHA256: b.SHA256, Served: true}}
	if s.siteSeal(w, b, "1:2:3:4/5:6:7:8", 5) != "0de68b6dd3ec3728860250a56a687c47ffab4cb6f65cce176d29e747fc137ab1" {
		t.Fatal("site review v1 framing changed")
	}
}

// Hash private synthetic fixture data in memory. Reading can advance atime;
// the data, entry names, mode, inode, change and modification times must not.
func releaseFingerprint(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	must(t, filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(h, "%q:%d:%d:%d:%d:%v\n", path, info.Mode(), stat.Ino, info.Size(), info.ModTime().UnixNano(), stat.Ctim)
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%q\n", target)
		} else if info.Mode().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%x\n", sha256.Sum256(body))
		}
		return nil
	}))
	return string(h.Sum(nil))
}

func TestSiteProofReadOnly(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	stage := stagedFixture(t, w, src)
	b := siteBinding(Proof{Current: stage.ID, SHA256: stage.SHA256, IndexSHA256: stage.IndexSHA256})
	if got, err := w.ReviewSite(ctx, b); err == nil || got != (SiteProof{}) {
		t.Fatal("unserved stage reviewed")
	}
	p, err := w.ActivateReviewed(ctx, stage)
	must(t, err)
	if b != siteBinding(p) || p.IndexBytes != 5 {
		t.Fatal("wrong publication")
	}
	before := releaseFingerprint(t, w.Root)
	review, err := w.ReviewSite(ctx, b)
	must(t, err)
	if review.IndexBytes != 5 || !digestRE.MatchString(review.Seal) || review.Seal == stage.Seal {
		t.Fatal("wrong proof")
	}
	reopened := PrivateWorkspace{Root: w.Root}
	again, err := reopened.ReviewSite(ctx, b)
	must(t, err)
	if review != again {
		t.Fatal("unchanged selection lost proof on reopen")
	}
	must(t, reopened.VerifySite(ctx, b, review))
	encoded, err := json.Marshal(review)
	must(t, err)
	if string(encoded) != fmt.Sprintf(`{"index_bytes":5,"seal":"%s"}`, review.Seal) ||
		strings.Contains(fmt.Sprintf("%+v %#v", review, review), review.Seal) {
		t.Fatal("unexpected output fields")
	}
	fields, err := json.Marshal(b)
	must(t, err)
	if string(fields) != "{}" {
		t.Fatal("binding identity disclosed")
	}

	// Each changed but well-formed inventory field must require review.
	for _, mutate := range []func(*SiteBinding){
		func(x *SiteBinding) { x.Domain = "other.test" },
		func(x *SiteBinding) { x.Team = "other" },
		func(x *SiteBinding) { x.Project = "other" },
		func(x *SiteBinding) { x.Environment = "other" },
		func(x *SiteBinding) { x.InventorySHA256 = strings.Repeat("f", 64) },
		func(x *SiteBinding) { x.InventoryIdentity = strings.Repeat("e", 64) },
	} {
		x := b
		mutate(&x)
		if w.VerifySite(ctx, x, review) != ErrSelection {
			t.Fatal("different owner or static generation accepted")
		}
		changed, err := w.ReviewSite(ctx, x)
		must(t, err)
		if changed == review {
			t.Fatal("binding omitted from seal")
		}
	}
	for _, mutate := range []func(*SiteBinding){
		func(x *SiteBinding) { x.Current = "20000101-000000-nogit" },
		func(x *SiteBinding) { x.Current = "20260229-000000-nogit" },
		func(x *SiteBinding) { x.SHA256 = strings.Repeat("0", 64) },
		func(x *SiteBinding) { x.IndexSHA256 = strings.Repeat("0", 64) },
		func(x *SiteBinding) { x.Domain = "other.example.com" },
		func(x *SiteBinding) { x.Domain = "Sample.test" },
		func(x *SiteBinding) { x.Domain = "bad\x00.test" },
		func(x *SiteBinding) { x.Team = "" },
		func(x *SiteBinding) { x.Project = strings.Repeat("x", 41) },
		func(x *SiteBinding) { x.Environment = " prod " },
		func(x *SiteBinding) { x.InventorySHA256 = strings.Repeat("a", 63) },
		func(x *SiteBinding) { x.InventoryIdentity = strings.Repeat("A", 64) },
	} {
		x := b
		mutate(&x)
		if got, err := w.ReviewSite(ctx, x); err == nil || got != (SiteProof{}) || w.VerifySite(ctx, x, review) == nil {
			t.Fatal("invalid binding granted")
		}
	}
	for _, wrong := range []SiteProof{
		{}, {0, review.Seal}, {maxFile + 1, review.Seal}, {6, review.Seal},
		{5, stage.Seal}, {5, b.IndexSHA256}, {5, strings.Repeat("A", 64)}, {5, strings.Repeat("1", 65536)},
	} {
		if w.VerifySite(ctx, b, wrong) != ErrSelection {
			t.Fatal("invalid or wrong-purpose proof accepted")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := w.ReviewSite(canceled, b); err != context.Canceled || got != (SiteProof{}) || w.VerifySite(canceled, b, review) != context.Canceled {
		t.Fatal("ignored cancellation")
	}
	held, err := w.open(ctx)
	must(t, err)
	got, reviewErr := w.ReviewSite(ctx, b)
	verifyErr := w.VerifySite(ctx, b, review)
	held.close()
	if got != (SiteProof{}) || reviewErr != ErrWorkspace || verifyErr != ErrWorkspace {
		t.Fatal("release lease bypassed")
	}
	must(t, w.VerifySite(ctx, b, review))
	if releaseFingerprint(t, w.Root) != before {
		t.Fatal("site read modified release root")
	}
}

func TestSiteProofReopenAfterRollback(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	first := publishFixture(t, w, src)
	b := siteBinding(first)
	original, err := w.ReviewSite(ctx, b)
	must(t, err)
	writeIndex(t, src, "second")
	stage := stagedFixture(t, w, src)
	if w.VerifySite(ctx, b, original) != ErrSelection {
		t.Fatal("new stage did not invalidate review")
	}
	pending, err := w.ReviewSite(ctx, b)
	must(t, err)
	second, err := w.ActivateReviewed(ctx, stage)
	must(t, err)
	if w.VerifySite(ctx, b, pending) != ErrSelection {
		t.Fatal("review survived switch")
	}
	_, err = w.Rollback(ctx, second.Current, first.Current)
	must(t, err)
	if w.VerifySite(ctx, b, original) != ErrSelection || w.VerifySite(ctx, b, pending) != ErrSelection {
		t.Fatal("stale review survived rollback")
	}
	fresh, err := w.ReviewSite(ctx, b)
	must(t, err)
	reopened := PrivateWorkspace{Root: w.Root}
	must(t, reopened.VerifySite(ctx, b, fresh))

	// Both releases are already served. A second round trip changes the
	// actual link, but neither the release inventory nor the chosen ID.
	f := fixture{w.Root, src.Dir}
	before := f.status(t)
	f.run(t, 0, "activate", "--id", second.Current)
	_, err = reopened.Rollback(ctx, second.Current, first.Current)
	must(t, err)
	after := f.status(t)
	if before.Current != after.Current || !slices.Equal(before.Releases, after.Releases) {
		t.Fatal("fixture changed inventory")
	}
	if reopened.VerifySite(ctx, b, fresh) != ErrSelection {
		t.Fatal("same-ID rollback reused an old link review")
	}
	latest, err := reopened.ReviewSite(ctx, b)
	must(t, err)
	must(t, w.VerifySite(ctx, b, latest))
}

func TestSiteProofSwappedRoot(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	b := siteBinding(publishFixture(t, w, src))
	review, err := w.ReviewSite(ctx, b)
	must(t, err)
	moved := PrivateWorkspace{Root: w.Root + "-moved"}
	must(t, os.Rename(w.Root, moved.Root))
	if moved.VerifySite(ctx, b, review) != ErrSelection {
		t.Fatal("renamed root accepted")
	}
	// Replace just the top-level directory. Keep the *identical* marker
	// key, current symlink, checkpoints, served receipts and index inodes.
	must(t, os.Mkdir(w.Root, 0700))
	for _, name := range []string{marker, "releases", "served", "current"} {
		must(t, os.Rename(filepath.Join(moved.Root, name), filepath.Join(w.Root, name)))
	}
	if w.VerifySite(ctx, b, review) != ErrSelection {
		t.Fatal("replaced root accepted")
	}
	next, err := w.ReviewSite(ctx, b)
	must(t, err)
	must(t, w.VerifySite(ctx, b, next))
	// A previously opened lease no longer identifies the named path.
	held, err := w.open(ctx)
	must(t, err)
	defer held.close()
	must(t, os.Rename(w.Root, w.Root+"-old"))
	must(t, os.Mkdir(w.Root, 0700))
	if _, err := held.siteIdentity(w); err != ErrWorkspace {
		t.Fatal("lease followed replacement")
	}
}

func TestSiteProofCorruption(t *testing.T) {
	for _, part := range []string{"served", "checkpoint", "tree", "index", "marker", "current"} {
		t.Run(part, func(t *testing.T) {
			ctx := context.Background()
			w, src := workspaceFixture(t)
			must(t, os.WriteFile(filepath.Join(src.Dir, "extra.css"), []byte("synthetic"), 0600))
			b := siteBinding(publishFixture(t, w, src))
			review, err := w.ReviewSite(ctx, b)
			must(t, err)
			path := func(name string) string { return filepath.Join(w.Root, "releases", b.Current, name) }
			switch part {
			case "served":
				must(t, os.Remove(filepath.Join(w.Root, "served", b.Current)))
			case "checkpoint":
				must(t, os.WriteFile(path(checkpoint), []byte("other"), 0600))
			case "tree":
				must(t, os.WriteFile(path("extra.css"), []byte("untrusted"), 0600))
			case "index":
				must(t, os.WriteFile(path("index.html"), []byte("other"), 0600))
			case "marker":
				must(t, os.Chmod(filepath.Join(w.Root, marker), 0644))
			case "current":
				must(t, os.Remove(filepath.Join(w.Root, "current")))
			}
			before := releaseFingerprint(t, w.Root)
			if got, err := w.ReviewSite(ctx, b); err == nil || got != (SiteProof{}) || w.VerifySite(ctx, b, review) == nil {
				t.Fatal("invalid release accepted")
			}
			if releaseFingerprint(t, w.Root) != before {
				t.Fatal("rejection wrote to workspace")
			}
		})
	}
}
