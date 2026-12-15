// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

func TestStageOwnershipAndNames(t *testing.T) {
	for _, ids := range [][4]int{{0, 0, 0, 0}, {0, 1000, 1000, 1000}, {1000, 0, 1000, 1000}, {1000, 1000, 0, 0}, {1000, 1001, 1000, 1000}, {1000, 1000, 1000, 1001}} {
		if ordinaryUser(ids[0], ids[1], ids[2], ids[3]) {
			t.Fatal(ids)
		}
	}
	dst := disposable(t)
	parent := filepath.Dir(dst)
	root := filepath.Dir(parent)
	b := stageFixture(t)
	reject := func(path string) {
		t.Helper()
		r := bytes.NewReader(b)
		v, err := StageStatic(context.Background(), r, pin(b), path)
		if err != ErrStageConflict || v != (StageReceipt{}) || r.Len() != len(b) {
			t.Fatal("failed to reject destination before input", err)
		}
	}
	for _, path := range []string{"", "site", "/srv/noust-restore-frozen/site", parent + "/./site", parent + "/other", dst + "/", root + "/site", parent + "-wrong/site", parent + "/../site"} {
		reject(path)
	}
	requireStage(t, os.Chmod(parent, 0755))
	reject(dst)
	requireStage(t, os.Chmod(parent, 0700))
	requireStage(t, os.Chmod(root, 0777))
	reject(dst)
	requireStage(t, os.Chmod(root, 0700))
	fi, err := os.Stat(parent)
	requireStage(t, err)
	if allowedDirectory(foreignDirectory{fi}, false, true) {
		t.Fatal("wrong owner accepted")
	}
	alias := filepath.Join(root, "noust-restore-symlink")
	requireStage(t, os.Symlink(parent, alias))
	reject(filepath.Join(alias, "site"))
	reject(filepath.Join(alias, filepath.Base(parent), "site"))
	f, err := os.Open(parent)
	requireStage(t, err)
	requireStage(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	reject(dst)
	requireStage(t, f.Close())
	for _, marker := range []string{".noust-go-static-v1", ".noust-go-static-pair-v2"} {
		path := filepath.Join(root, marker)
		requireStage(t, os.WriteFile(path, nil, 0600))
		reject(dst)
		requireStage(t, os.Remove(path))
	}
	assertEmpty(t, dst)
}

type foreignDirectory struct{ os.FileInfo }

func (f foreignDirectory) Sys() any {
	s := *f.FileInfo.Sys().(*syscall.Stat_t)
	s.Uid++
	return &s
}

func TestStageRefusesPriorEntries(t *testing.T) {
	archive := stageFixture(t)
	for _, kind := range []string{"directory", "file", "link", "hidden", "residue"} {
		t.Run(kind, func(t *testing.T) {
			dst := disposable(t)
			other := filepath.Join(t.TempDir(), "unchanged")
			requireStage(t, os.WriteFile(other, []byte("before"), 0600))
			name := dst
			switch kind {
			case "directory":
				requireStage(t, os.Mkdir(dst, 0700))
			case "file":
				requireStage(t, os.WriteFile(dst, []byte("already here"), 0600))
			case "link":
				requireStage(t, os.Symlink(other, dst))
			case "hidden":
				name = filepath.Join(filepath.Dir(dst), ".existing")
				requireStage(t, os.WriteFile(name, nil, 0600))
			case "residue":
				name = filepath.Join(filepath.Dir(dst), pendingName)
				requireStage(t, os.Mkdir(name, 0700))
			}
			before, err := os.Lstat(name)
			requireStage(t, err)
			if v, err := StageStatic(context.Background(), bytes.NewReader(archive), pin(archive), dst); err != ErrStageConflict || v != (StageReceipt{}) {
				t.Fatal(v, err)
			}
			after, err := os.Lstat(name)
			if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() {
				t.Fatal("prior entry changed")
			}
			content, err := os.ReadFile(other)
			if err != nil || string(content) != "before" {
				t.Fatal("followed alias")
			}
		})
	}
}

// Internal-only failure seam. These tests run on private scratch directories,
// never on a release, a user directory or an actual restore target.
type faultStorage struct {
	nativeStageOps
	kind      string
	cancel    context.CancelFunc
	committed bool
	other     string
}

func (f *faultStorage) sync(file *os.File) error {
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	root := stat.IsDir() && filepath.Base(file.Name()) == pendingName
	switch {
	case f.kind == "file-sync" && !stat.IsDir():
		return errors.New("private detail")
	case f.kind == "directory-sync" && stat.IsDir():
		return errors.New("private detail")
	case f.kind == "cancel" && !stat.IsDir():
		f.cancel()
	case f.kind == "after-sync" && f.committed:
		return errors.New("private detail")
	case f.kind == "tamper" && root:
		return os.WriteFile(stagedChild(file, "index.html"), []byte("other"), 0600)
	case f.kind == "mode" && root:
		return os.Chmod(stagedChild(file, "index.html"), 0644)
	case f.kind == "link" && root:
		return os.Link(stagedChild(file, "index.html"), f.other)
	case f.kind == "swap" && root:
		if err := os.Rename(stagedChild(file, "index.html"), f.other); err != nil {
			return err
		}
		return os.Symlink(f.other, stagedChild(file, "index.html"))
	}
	return file.Sync()
}
func (f *faultStorage) publish(parent *os.File) error {
	if f.kind == "rename" {
		return ErrIO
	}
	if f.kind == "unsupported" {
		return ErrStageUnsupported
	}
	if f.kind == "conflict" {
		// Empty competing destination: plain rename(2) would replace it.
		if err := os.Mkdir(stagedChild(parent, siteName), 0700); err != nil {
			return err
		}
	}
	err := f.nativeStageOps.publish(parent)
	f.committed = err == nil
	return err
}

func TestStageFailureCleanupAndRetry(t *testing.T) {
	b := stageFixture(t)
	for kind, want := range map[string]error{"file-sync": ErrIO, "directory-sync": ErrIO, "rename": ErrIO, "unsupported": ErrStageUnsupported, "cancel": context.Canceled, "tamper": ErrStageChanged, "mode": ErrStageChanged, "link": ErrStageChanged} {
		t.Run(kind, func(t *testing.T) {
			dst := disposable(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := &faultStorage{kind: kind, cancel: cancel, other: filepath.Join(t.TempDir(), "other")}
			v, err := stageWith(ctx, bytes.NewReader(b), pin(b), dst, ops)
			if err != want || v != (StageReceipt{}) || ops.committed {
				t.Fatal(v, err)
			}
			assertEmpty(t, dst)
			_, err = StageStatic(context.Background(), bytes.NewReader(b), pin(b), dst)
			requireStage(t, err)
		})
	}
}

func TestStageRaceAndPostCommit(t *testing.T) {
	b := stageFixture(t)
	for _, kind := range []string{"conflict", "after-sync", "swap"} {
		t.Run(kind, func(t *testing.T) {
			dst := disposable(t)
			ops := &faultStorage{kind: kind, other: filepath.Join(t.TempDir(), "other")}
			v, err := stageWith(context.Background(), bytes.NewReader(b), pin(b), dst, ops)
			switch kind {
			case "conflict":
				if err != ErrStageConflict || v != (StageReceipt{}) {
					t.Fatal(v, err)
				}
				entries, e := os.ReadDir(dst)
				if e != nil || len(entries) != 0 {
					t.Fatal("competing destination replaced")
				}
			case "after-sync":
				if err != ErrStageSync || v.Files != 5 || !ops.committed {
					t.Fatal(v, err)
				}
				content, e := os.ReadFile(filepath.Join(dst, "index.html"))
				if e != nil || string(content) != "hello" {
					t.Fatal("committed content missing")
				}
			case "swap":
				if err != ErrStageCleanup || v != (StageReceipt{}) {
					t.Fatal(v, err)
				}
				content, e := os.ReadFile(ops.other)
				if e != nil || string(content) != "hello" {
					t.Fatal("foreign file changed")
				}
				if _, e := os.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("unexpected publication")
				}
				return
			}
			if _, e := os.Lstat(filepath.Join(filepath.Dir(dst), pendingName)); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("unpublished residue")
			}
			if _, e := StageStatic(context.Background(), bytes.NewReader(b), pin(b), dst); e != ErrStageConflict {
				t.Fatal("reused stage")
			}
		})
	}
}

func TestStageSingleWinner(t *testing.T) {
	dst := disposable(t)
	b := stageFixture(t)
	start := make(chan struct{})
	var wait sync.WaitGroup
	var errs [2]error
	for i := range errs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, errs[i] = StageStatic(context.Background(), bytes.NewReader(b), pin(b), dst)
		}()
	}
	close(start)
	wait.Wait()
	if !((errs[0] == nil && errs[1] == ErrStageConflict) || (errs[1] == nil && errs[0] == ErrStageConflict)) {
		t.Fatal(errs)
	}
}

func TestStageEntryLimit(t *testing.T) {
	if !stageFits(Plan{Files: stageMaxEntries - 1, Directories: 1, DataBytes: stageMaxBytes}) ||
		stageFits(Plan{Files: 1, DataBytes: stageMaxBytes + 1}) ||
		stageFits(Plan{Files: stageMaxEntries, Directories: 1}) {
		t.Fatal("bad release boundary")
	}
	dst := disposable(t)
	files := []File{file("index.html", "index")}
	for i := 0; i < stageMaxEntries; i++ {
		files = append(files, file(fmt.Sprintf("file%04d", i), ""))
	}
	b := write(t, files)
	if _, err := StageStatic(context.Background(), bytes.NewReader(b), pin(b), dst); err != ErrLimit {
		t.Fatal(err)
	}
	assertEmpty(t, dst)
}

type movedParent struct {
	*bytes.Reader
	parent string
	moved  bool
}

func (m *movedParent) Read(buf []byte) (int, error) {
	n, err := m.Reader.Read(buf)
	if n > 0 && !m.moved {
		if err := os.Rename(m.parent, m.parent+"-held"); err != nil {
			return 0, err
		}
		if err := os.Mkdir(m.parent, 0700); err != nil {
			return 0, err
		}
		m.moved = true
	}
	return n, err
}

func TestStageRefusesExchangedParent(t *testing.T) {
	b := stageFixture(t)
	dst := disposable(t)
	src := &movedParent{Reader: bytes.NewReader(b), parent: filepath.Dir(dst)}
	if v, err := StageStatic(context.Background(), src, pin(b), dst); err != ErrStageConflict || v != (StageReceipt{}) || !src.moved {
		t.Fatal(v, err)
	}
	assertEmpty(t, dst)
	assertEmpty(t, filepath.Join(src.parent+"-held", "site"))
}
