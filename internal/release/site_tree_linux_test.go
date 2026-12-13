// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func reviewedSiteTree(t *testing.T, w PrivateWorkspace, src Source) (SiteBinding, SiteProof) {
	t.Helper()
	b := siteBinding(publishFixture(t, w, src))
	review, err := w.ReviewSite(context.Background(), b)
	must(t, err)
	return b, review
}

func TestReadSiteTreeExactSnapshot(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	must(t, os.MkdirAll(filepath.Join(src.Dir, "assets", "img"), 0700))
	want := []SiteFile{
		{"assets/a.css", []byte("PRIVATE-style")},
		{"assets/img/pixels.bin", []byte{0, 1, 2, 255, 0}},
		{"assets/img/zero", []byte{}},
		{"index.html", []byte("PRIVATE-index")},
		{"zero", []byte{}},
	}
	for _, f := range want {
		must(t, os.WriteFile(filepath.Join(src.Dir, f.Name), f.Data, 0600))
	}
	b, proof := reviewedSiteTree(t, w, src)
	writeIndex(t, src, "source no longer selected")
	before := releaseFingerprint(t, filepath.Dir(w.Root))
	tree, err := (PrivateWorkspace{Root: w.Root}).ReadSiteTree(ctx, b, proof)
	must(t, err)
	defer tree.Clear()
	if releaseFingerprint(t, filepath.Dir(w.Root)) != before {
		t.Fatal("snapshot changed persistent state")
	}
	if len(tree.Files) != len(want) {
		t.Fatal("missing files or private marker included")
	}
	for i, f := range tree.Files {
		if f.Name != want[i].Name || !bytes.Equal(f.Data, want[i].Data) || f.Data == nil {
			t.Fatal("wrong snapshot member")
		}
	}
	for _, v := range []any{tree, tree.Files[0]} {
		raw, err := json.Marshal(v)
		must(t, err)
		displayed := fmt.Sprintf("%+v %#v", v, v)
		if string(raw) != "{}" || strings.Contains(displayed, "PRIVATE") || strings.Contains(displayed, "assets/") {
			t.Fatal("private snapshot exposed")
		}
	}
	// Nothing pins a reader, writer, or source name after synchronous return.
	next := publishFixture(t, w, src)
	if next.Current == b.Current || !bytes.Equal(tree.Files[3].Data, want[3].Data) {
		t.Fatal("snapshot changed with selection")
	}
	if stale, err := w.ReadSiteTree(ctx, b, proof); err == nil || len(stale.Files) > 0 {
		t.Fatal("old review returned data")
	}

	aliases := slices.Clone(tree.Files)
	tree.Clear()
	tree.Clear()
	if tree.Files != nil {
		t.Fatal("retained snapshot")
	}
	for _, f := range aliases {
		for _, x := range f.Data {
			if x != 0 {
				t.Fatal("retained payload bytes")
			}
		}
	}
}

func TestReadSiteTreeGate(t *testing.T) {
	ctx := context.Background()
	w, src := workspaceFixture(t)
	b, p := reviewedSiteTree(t, w, src)
	deny := func(ctx context.Context, w PrivateWorkspace, b SiteBinding, p SiteProof, want error) {
		t.Helper()
		tree, err := w.ReadSiteTree(ctx, b, p)
		if tree.Files != nil || err != want {
			t.Fatalf("unexpected snapshot rejection %v", err)
		}
	}
	changed := b
	changed.Team = "unrelated"
	deny(ctx, w, changed, p, ErrSelection)
	changed = b
	changed.InventoryIdentity = strings.Repeat("e", 64)
	deny(ctx, w, changed, p, ErrSelection)
	deny(ctx, w, b, SiteProof{}, ErrSelection)
	deny(ctx, w, b, SiteProof{IndexBytes: p.IndexBytes + 1, Seal: p.Seal}, ErrSelection)
	deny(ctx, w, b, SiteProof{IndexBytes: p.IndexBytes, Seal: strings.Repeat("0", 64)}, ErrSelection)
	deny(ctx, PrivateWorkspace{Root: filepath.Join(w.Root, "current")}, b, p, ErrWorkspace)
	deny(ctx, PrivateWorkspace{Root: filepath.Join(w.Root, "releases", b.Current)}, b, p, ErrWorkspace)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	deny(canceled, w, b, p, context.Canceled)
	held, err := w.open(ctx)
	must(t, err)
	deny(ctx, w, b, p, ErrWorkspace)
	held.close()
	must(t, w.VerifySite(ctx, b, p))
	// An unsupported empty directory must not silently disappear from
	// an archive, but still works in the existing non-export paths.
	must(t, os.MkdirAll(filepath.Join(src.Dir, "assets", "empty"), 0700))
	b, p = reviewedSiteTree(t, w, src)
	deny(ctx, w, b, p, ErrSelection)
	must(t, w.VerifySite(ctx, b, p))
}

func TestReadSiteTreeInvalidMembers(t *testing.T) {
	ctx := context.Background()
	for _, which := range []string{"symlink", "hardlink", "wrong-size", "same-size", "hidden", "receipt"} {
		t.Run(which, func(t *testing.T) {
			w, src := workspaceFixture(t)
			b, p := reviewedSiteTree(t, w, src)
			selected := filepath.Join(w.Root, "releases", b.Current)
			page := filepath.Join(selected, "index.html")
			switch which {
			case "symlink":
				must(t, os.Symlink("index.html", filepath.Join(selected, "alias")))
			case "hardlink":
				must(t, os.Link(page, filepath.Join(selected, "alias")))
			case "wrong-size":
				must(t, os.Truncate(page, 4))
			case "same-size":
				must(t, os.WriteFile(page, []byte("other"), 0600))
			case "hidden":
				must(t, os.WriteFile(filepath.Join(selected, ".secret"), []byte("x"), 0600))
			case "receipt":
				must(t, os.Remove(filepath.Join(w.Root, "served", b.Current)))
			}
			before := releaseFingerprint(t, w.Root)
			tree, err := w.ReadSiteTree(ctx, b, p)
			if err == nil || tree.Files != nil || releaseFingerprint(t, w.Root) != before {
				t.Fatal("partial snapshot escaped rejection")
			}
		})
	}
}

// Invoke a test-only interruption at the bounded sink's context check.
// The scanner is synchronous; no production hook or timing race is needed.
type atCapturedFile struct {
	context.Context
	tree *SiteTree
	run  func()
}

func (c *atCapturedFile) Err() error {
	if len(c.tree.Files) > 0 && c.run != nil {
		run := c.run
		c.run = nil
		run()
	}
	return c.Context.Err()
}

func TestSiteTreeInterruptedScan(t *testing.T) {
	for _, which := range []string{"cancel", "append", "truncate", "replace-file", "replace-selection", "receipt"} {
		t.Run(which, func(t *testing.T) {
			w, src := workspaceFixture(t)
			b, p := reviewedSiteTree(t, w, src)
			bg, cancel := context.WithCancel(context.Background())
			defer cancel()
			held, err := w.open(bg)
			must(t, err)
			defer held.close()
			var tree SiteTree
			defer tree.Clear()
			ctx := &atCapturedFile{Context: bg, tree: &tree}
			page := filepath.Join(w.Root, "releases", b.Current, "index.html")
			ctx.run = func() {
				switch which {
				case "cancel":
					cancel()
				case "append":
					f, err := os.OpenFile(page, os.O_WRONLY|os.O_APPEND, 0)
					must(t, err)
					_, err = f.Write([]byte("!"))
					must(t, err)
					must(t, f.Close())
				case "truncate":
					must(t, os.Truncate(page, 1))
				case "replace-file":
					must(t, os.WriteFile(page+"-new", []byte("first"), 0600))
					must(t, os.Rename(page+"-new", page))
				case "replace-selection":
					path := filepath.Join(w.Root, "current")
					must(t, os.Symlink("releases/"+b.Current, path+"-new"))
					must(t, os.Rename(path+"-new", path))
				case "receipt":
					must(t, os.Remove(filepath.Join(w.Root, "served", b.Current)))
				}
			}
			if held.readSiteTree(ctx, w, b, p, &tree) == nil || ctx.run != nil {
				t.Fatal("interrupted capture passed")
			}
		})
	}
}

func TestCaptureBounds(t *testing.T) {
	var tree SiteTree
	defer tree.Clear()
	sink := tree.file(context.Background(), "index.html", 3)
	n, err := sink.Write([]byte("abc"))
	if n != 3 || err != nil {
		t.Fatal("exact fill failed")
	}
	if n, err := sink.Write([]byte("x")); n != 0 || err != ErrSelection || string(tree.Files[0].Data) != "abc" {
		t.Fatal("growth was accepted")
	}
	if _, err := scanTree(context.Background(), nil, nil, false, &tree); err != ErrSelection {
		t.Fatal("attempted to capture untrusted source")
	}
}
