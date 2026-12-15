// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func rejectLocation(t *testing.T, dst string, roots [2]string) {
	t.Helper()
	src := new(forbiddenInput)
	got, err := ExportStatic(context.Background(), dst, sample, []File{{"index.html", 1, src}}, roots)
	if got != (ExportReceipt{}) || err != ErrExportConflict || src.reads.Load() != 0 {
		t.Fatal("unsafe location reached input or returned wrong error", err)
	}
}

func TestExportParentAndProtectedLocations(t *testing.T) {
	dst, roots := exportFixture(t)
	parent := filepath.Dir(dst)
	base := filepath.Dir(parent)
	for _, path := range []string{"", exportName, parent + "/other", dst + "/", parent + "/./" + exportName,
		base + "/noust-export-short/" + exportName, "/srv/noust-export-example/" + exportName, strings.Repeat("x", 4096)} {
		rejectLocation(t, path, roots)
	}
	for _, loc := range [][2]string{{}, {roots[0], roots[0]}, {roots[0], base}, {parent, roots[1]},
		{roots[0], "relative"}, {roots[0], roots[1] + "/."}, {roots[0], base + "/absent"}} {
		rejectLocation(t, dst, loc)
	}
	for _, dir := range []string{parent, roots[0], roots[1]} {
		requireStage(t, os.Chmod(dir, 0755))
		rejectLocation(t, dst, roots)
		requireStage(t, os.Chmod(dir, 0700))
	}
	requireStage(t, os.Chmod(base, 0777))
	rejectLocation(t, dst, roots)
	requireStage(t, os.Chmod(base, 0700))
	alias := filepath.Join(base, "noust-export-symlink")
	requireStage(t, os.Symlink(parent, alias))
	rejectLocation(t, filepath.Join(alias, exportName), roots)
	rejectLocation(t, dst, [2]string{alias, roots[1]})
	ancestorAlias := filepath.Join(base, "ancestor")
	requireStage(t, os.Symlink(base, ancestorAlias))
	rejectLocation(t, filepath.Join(ancestorAlias, filepath.Base(parent), exportName), roots)
	for _, ancestor := range roots {
		d, err := os.MkdirTemp(ancestor, "noust-export-")
		requireStage(t, err)
		rejectLocation(t, filepath.Join(d, exportName), roots)
	}
	for _, name := range []string{".noust-snapshot-v1", ".noust-go-static-v1", ".noust-go-static-pair-v2"} {
		path := filepath.Join(base, name)
		requireStage(t, os.WriteFile(path, nil, 0600))
		rejectLocation(t, dst, roots)
		requireStage(t, os.Remove(path))
	}
	dir, err := os.Open(parent)
	requireStage(t, err)
	defer dir.Close()
	requireStage(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	rejectLocation(t, dst, roots)
	assertEmpty(t, dst)
}

func TestExportDisjointByIdentityAndPath(t *testing.T) {
	dst, roots := exportFixture(t)
	parent, layout, err := openExport(dst, roots)
	requireStage(t, err)
	defer parent.Close()
	// Distinct spellings of the same directory, including an ancestor
	// of the output. Exercise identity overlap without mounting anything.
	for i := 1; i <= 2; i++ {
		item := layout
		item.paths[i] = filepath.Dir(layout.paths[0])
		if item.disjoint() {
			t.Fatal("accepted nested spelling")
		}
		for _, id := range layout.chains[0] {
			item := layout
			item.chains[i] = []exportDirID{id}
			if item.disjoint() {
				t.Fatal("accepted aliased root")
			}
		}
	}
}

func TestExportExistingEntriesNeverChanged(t *testing.T) {
	for _, name := range []string{"file", "directory", "link", "hardlink", "residue", "stray", "fifo"} {
		t.Run(name, func(t *testing.T) {
			dst, roots := exportFixture(t)
			other := filepath.Join(t.TempDir(), "unrelated")
			requireStage(t, os.WriteFile(other, []byte("unchanged"), 0600))
			entry := dst
			switch name {
			case "directory":
				requireStage(t, os.Mkdir(dst, 0700))
			case "link":
				requireStage(t, os.Symlink(other, dst))
			case "hardlink":
				requireStage(t, os.Link(other, dst))
			case "fifo":
				requireStage(t, syscall.Mkfifo(dst, 0600))
			default:
				if name == "residue" {
					entry = filepath.Join(filepath.Dir(dst), pendingName)
				} else if name == "stray" {
					entry = filepath.Join(filepath.Dir(dst), ".hidden")
				}
				requireStage(t, os.WriteFile(entry, []byte("prior"), 0600))
			}
			before, err := os.Lstat(entry)
			requireStage(t, err)
			rejectLocation(t, dst, roots)
			after, err := os.Lstat(entry)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() {
				t.Fatal("existing entry changed")
			}
			data, err := os.ReadFile(other)
			if err != nil || string(data) != "unchanged" {
				t.Fatal("followed alias")
			}
		})
	}
}

// Inject failures at storage boundaries in isolated fixtures only.
type exportFault struct {
	nativeExportOps
	onFile, onParent func(*os.File) error
	onPublish        func() error
}

func (f exportFault) sync(file *os.File) error {
	fi, err := file.Stat()
	if err != nil {
		return err
	}
	hook := f.onFile
	if fi.IsDir() {
		hook = f.onParent
	}
	if hook != nil {
		if err := hook(file); err != nil {
			return err
		}
	}
	return file.Sync()
}

func (f exportFault) publish(dir *os.File) error {
	if f.onPublish != nil {
		if err := f.onPublish(); err != nil {
			return err
		}
	}
	return f.nativeExportOps.publish(dir)
}

func TestExportPrecommitRefusals(t *testing.T) {
	for _, kind := range []string{"file-sync", "cancel", "tamper", "mode", "parent", "root", "marker", "rename", "unsupported", "linked", "replaced", "rival"} {
		t.Run(kind, func(t *testing.T) {
			dst, roots := exportFixture(t)
			parent := filepath.Dir(dst)
			pending := filepath.Join(parent, pendingName)
			other := filepath.Join(filepath.Dir(parent), "other")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := ErrExportConflict
			ops := exportFault{}
			switch kind {
			case "file-sync":
				want = ErrIO
				ops.onFile = func(*os.File) error { return errors.New("PRIVATE") }
			case "cancel":
				want = context.Canceled
				ops.onFile = func(*os.File) error { cancel(); return nil }
			case "tamper":
				want = ErrIntegrity
				ops.onFile = func(file *os.File) error {
					// Change gzip's OS header only: identical logical payload,
					// length and valid CRC, but a different compressed pin.
					_, err := file.WriteAt([]byte{42}, 9)
					return err
				}
			case "mode":
				ops.onFile = func(file *os.File) error { return file.Chmod(0644) }
			case "parent", "root":
				dir := parent
				if kind == "root" {
					dir = roots[0]
				}
				ops.onFile = func(*os.File) error {
					requireStage(t, os.Rename(dir, other))
					return os.Mkdir(dir, 0700)
				}
			case "marker":
				ops.onFile = func(*os.File) error {
					return os.WriteFile(filepath.Join(filepath.Dir(parent), ".noust-snapshot-v1"), nil, 0600)
				}
			case "rename", "unsupported":
				want = ErrIO
				if kind == "unsupported" {
					want = ErrExportUnsupported
				}
				ops.onPublish = func() error { return want }
			case "linked":
				want = ErrExportCleanup
				ops.onFile = func(*os.File) error { return os.Link(pending, other) }
			case "replaced":
				want = ErrExportCleanup
				ops.onFile = func(*os.File) error {
					requireStage(t, os.Rename(pending, other))
					return os.WriteFile(pending, []byte("rival"), 0600)
				}
			case "rival":
				// The final name appears after the last directory check.
				ops.onPublish = func() error { return os.WriteFile(dst, []byte("rival"), 0600) }
			}
			got, err := exportWith(ctx, dst, sample, exportFiles(), roots, ops)
			if err != want || got != (ExportReceipt{}) {
				t.Fatal("incorrect precommit failure", err)
			}
			if kind == "rival" || kind == "replaced" {
				path := dst
				if kind == "replaced" {
					path = pending
				}
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "rival" {
					t.Fatal("displaced rival")
				}
				list, err := os.ReadDir(parent)
				if err != nil || len(list) != 1 {
					t.Fatal("unwanted residue")
				}
			} else {
				assertEmpty(t, dst)
			}
			if kind == "parent" {
				assertEmpty(t, filepath.Join(other, exportName))
			}
		})
	}
}

func TestExportCommitPoint(t *testing.T) {
	for _, kind := range []string{"directory-sync", "cancel", "parent-moved", "corrupted"} {
		t.Run(kind, func(t *testing.T) {
			dst, roots := exportFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			actual := dst
			ops := exportFault{onParent: func(*os.File) error {
				switch kind {
				case "cancel":
					cancel()
				case "directory-sync":
					return errors.New("PRIVATE")
				case "corrupted":
					fi, err := os.Stat(dst)
					requireStage(t, err)
					out, err := os.OpenFile(dst, os.O_WRONLY, 0)
					requireStage(t, err)
					_, err = out.WriteAt([]byte{42}, 9)
					requireStage(t, err)
					requireStage(t, out.Close())
					requireStage(t, os.Chtimes(dst, fi.ModTime(), fi.ModTime()))
				case "parent-moved":
					other := filepath.Dir(dst) + "-moved"
					requireStage(t, os.Rename(filepath.Dir(dst), other))
					actual = filepath.Join(other, exportName)
				}
				return nil
			}}
			got, err := exportWith(ctx, dst, sample, exportFiles(), roots, ops)
			if got.Files != 3 {
				t.Fatal("missing committed plan")
			}
			if kind == "cancel" {
				if err != nil || got.Artifact != pin(write(t, exportFiles())).Artifact {
					t.Fatal("late cancellation hid successful publication")
				}
			} else if err != ErrExportSync || got.Artifact != (Artifact{}) {
				t.Fatal("issued pins on uncertain commit", err)
			}
			data, err := os.ReadFile(actual)
			expected := write(t, exportFiles())
			if kind == "corrupted" {
				expected[9] = 42 // keep even the damaged artifact for inspection
			}
			if err != nil || string(data) != string(expected) {
				t.Fatal("removed or changed committed output")
			}
		})
	}
}
