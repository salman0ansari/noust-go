// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

func child(d *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), name)
}

func modeOK(fi os.FileInfo, dir, private bool) bool {
	m, st := fi.Mode(), fi.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || m&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
		return false
	}
	if dir {
		return fi.IsDir() && m.Perm()&0500 == 0500 && (!private || m.Perm() == 0700)
	}
	return m.IsRegular() && st.Nlink == 1 && m.Perm()&0400 != 0 && m.Perm()&0111 == 0 &&
		(!private || m.Perm() == 0600)
}

// Opening any device, symlink, FIFO or substituted inode is refused.
func leaf(d *os.File, name string, dir, private bool) (*os.File, error) {
	path := child(d, name)
	before, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, ErrRoot
	}
	if !modeOK(before, dir, private) {
		return nil, ErrRoot
	}
	flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if dir {
		flags |= syscall.O_DIRECTORY
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, ErrRoot
	}
	after, err := f.Stat()
	parent, pe := d.Stat()
	if err != nil || pe != nil || !os.SameFile(before, after) || !modeOK(after, dir, private) ||
		parent.Sys().(*syscall.Stat_t).Dev != after.Sys().(*syscall.Stat_t).Dev {
		f.Close()
		return nil, ErrRoot
	}
	return f, nil
}

const outputPrefix = "noust-static-artifact-"

func absolute(root string) bool {
	return len(root) <= 1024 && filepath.IsAbs(root) && filepath.Clean(root) == root &&
		strings.HasPrefix(root, "/tmp/")
}

func rootDirectory(root string) (*os.File, error) {
	if !absolute(root) {
		return nil, ErrRoot
	}
	parent, err := protectedpath.OpenParent(root)
	if err != nil {
		return nil, ErrRoot
	}
	defer parent.Close()
	return leaf(parent, filepath.Base(root), true, true)
}

func checkSource(root string) (*os.File, error) {
	for p := root; p != "/" && p != "."; p = filepath.Dir(p) {
		if strings.HasPrefix(filepath.Base(p), outputPrefix) {
			return nil, ErrRoot
		}
	}
	d, err := rootDirectory(root)
	if err != nil {
		return nil, ErrRoot
	}
	if !unmanaged(d) {
		d.Close()
		return nil, ErrRoot
	}
	return d, nil
}

func unmanaged(d *os.File) bool {
	for _, reserved := range []string{
		".git", ".noust-deploy-fixture-v1", ".noust-go-static-v1", ".noust-go-static-pair-v2",
		".noust-static-job-lab-v1", ".noust-static-job-lab-v2", ".noust-snapshot-v1", ".noust-upgrade-copy-v1",
		".noust-go-install-v1",
	} {
		if _, err := os.Lstat(child(d, reserved)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func descend(root *os.File, rel string) (*os.File, error) {
	at, err := leaf(root, ".", true, false)
	if err != nil || rel == "" || rel == "." {
		return at, err
	}
	for _, part := range strings.Split(rel, "/") {
		next, err := leaf(at, part, true, false)
		at.Close()
		if err != nil {
			return nil, err
		}
		at = next
	}
	return at, nil
}

func readBound(d *os.File, name string, limit int, private bool) ([]byte, error) {
	f, err := leaf(d, name, false, private)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || before.Size() > int64(limit) {
		return nil, ErrArtifact
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	after, e := f.Stat()
	named, ne := os.Lstat(child(d, name))
	if err != nil || e != nil || ne != nil || len(data) > limit || int64(len(data)) != before.Size() ||
		!os.SameFile(before, after) || !os.SameFile(after, named) || !modeOK(named, false, private) ||
		!before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() {
		return nil, ErrArtifact
	}
	return data, nil
}

func names(d *os.File, max int) ([]string, error) {
	f, err := leaf(d, ".", true, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	v, err := f.Readdirnames(max + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(v) > max {
		return nil, ErrArtifact
	}
	return v, nil
}

func writeNew(d *os.File, name string, b []byte) error {
	f, err := os.OpenFile(child(d, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return ErrRoot
	}
	n, err := f.Write(b)
	if err == nil && n == len(b) {
		err = f.Sync()
	}
	c := f.Close()
	if n != len(b) || err != nil || c != nil {
		return ErrRoot
	}
	return nil
}
