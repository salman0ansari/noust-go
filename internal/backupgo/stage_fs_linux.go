// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// Like internal/release/fs_linux.go (package-private): only a pinned
// directory plus ONE validated child. Never follow an archive-supplied link.
func stagedChild(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

var fixtureName = regexp.MustCompile(`^noust-restore-[a-zA-Z0-9_-]{6,64}$`)

func ordinaryUser(uid, euid, gid, egid int) bool {
	return uid != 0 && uid == euid && gid != 0 && gid == egid
}

func openStagingParent(dst string) (*os.File, error) {
	if !ordinaryUser(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()) ||
		len(dst) > 4095 || !strings.HasPrefix(dst, "/tmp/") || filepath.Clean(dst) != dst ||
		strings.ContainsAny(dst, "\\\x00") || filepath.Base(dst) != siteName || !fixtureName.MatchString(filepath.Base(filepath.Dir(dst))) {
		return nil, ErrStageConflict
	}
	parent, err := os.Open("/")
	if err != nil {
		return nil, ErrIO
	}
	parts := strings.Split(filepath.Dir(dst)[1:], "/")
	for i, part := range parts {
		next, err := os.OpenFile(stagedChild(parent, part), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		parent.Close()
		if err != nil {
			return nil, ErrStageConflict
		}
		fi, err := next.Stat()
		if err != nil || !allowedDirectory(fi, i == 0, i+1 == len(parts)) {
			next.Close()
			return nil, ErrStageConflict
		}
		for _, marker := range []string{".noust-go-static-v1", ".noust-go-static-pair-v2"} {
			if _, err := os.Lstat(stagedChild(next, marker)); !errors.Is(err, os.ErrNotExist) {
				next.Close()
				return nil, ErrStageConflict
			}
		}
		parent = next
	}
	return parent, nil
}

func allowedDirectory(fi os.FileInfo, tmp, last bool) bool {
	uid := fi.Sys().(*syscall.Stat_t).Uid
	m := fi.Mode()
	if !m.IsDir() || m&(os.ModeSetgid|os.ModeSetuid) != 0 {
		return false
	}
	if tmp && uid == 0 {
		return m&os.ModeSticky != 0 || m.Perm()&0022 == 0
	}
	return uid == uint32(os.Geteuid()) && m&(os.ModeSticky|0022) == 0 && (!last || m.Perm() == 0700)
}

// Reopen the caller's spelling to detect a moved or exchanged parent while
// all writes stay relative to the original locked descriptor.
func unchangedParent(parent *os.File, dst string, pending bool) bool {
	again, err := openStagingParent(dst)
	if err != nil {
		return false
	}
	defer again.Close()
	fi, err := again.Stat()
	current, statErr := parent.Stat()
	if err != nil || statErr != nil || !os.SameFile(fi, current) {
		return false
	}
	names, err := again.Readdirnames(2)
	if err != nil && err != io.EOF {
		return false
	}
	if pending {
		return len(names) == 1 && names[0] == pendingName
	}
	return len(names) == 0
}

type stageNode struct {
	info     os.FileInfo
	children map[string]*stageNode // nil for a regular file
	size     int64
	digest   [sha256.Size]byte
}

func (n *stageNode) matches(parent *os.File, name string) bool {
	got, err := os.Lstat(stagedChild(parent, name))
	return err == nil && n.info != nil && os.SameFile(got, n.info)
}

func (n *stageNode) safe(parent *os.File, fi os.FileInfo) bool {
	p, err := parent.Stat()
	if err != nil || n.info == nil || !os.SameFile(n.info, fi) {
		return false
	}
	stat := fi.Sys().(*syscall.Stat_t)
	if stat.Uid != uint32(os.Geteuid()) || stat.Dev != p.Sys().(*syscall.Stat_t).Dev {
		return false
	}
	if n.children != nil {
		return fi.Mode() == os.ModeDir|0700
	}
	return fi.Mode() == 0600 && stat.Nlink == 1
}

func (n *stageNode) intact(parent *os.File, name string) bool {
	fi, err := os.Lstat(stagedChild(parent, name))
	return err == nil && n.safe(parent, fi) && (n.children != nil || fi.Size() == n.size)
}

func (n *stageNode) open(parent *os.File, name string) (*os.File, error) {
	path := stagedChild(parent, name)
	fi, err := os.Lstat(path)
	if err != nil || !n.safe(parent, fi) {
		return nil, ErrStageChanged
	}
	flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if n.children != nil {
		flags |= syscall.O_DIRECTORY
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, ErrStageChanged
	}
	after, err := f.Stat()
	if err != nil || !n.safe(parent, after) {
		f.Close()
		return nil, ErrStageChanged
	}
	return f, nil
}

func (n *stageNode) makeDir(parent *os.File, name string) error {
	path := stagedChild(parent, name)
	if err := os.Mkdir(path, 0700); err != nil {
		return ErrStageConflict
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() {
		return ErrStageCleanup
	}
	n.info = fi
	n.children = make(map[string]*stageNode)
	if !n.safe(parent, fi) {
		if !n.matches(parent, name) || os.Remove(path) != nil {
			return ErrStageCleanup
		}
		return ErrStageConflict
	}
	return nil
}

func (n *stageNode) copyMember(ctx context.Context, dir *os.File, relative string, m member, r io.Reader, buf []byte, ops stageOps) error {
	name, rest, more := strings.Cut(relative, "/")
	if more {
		parent := n.children[name]
		if parent == nil || parent.children == nil {
			return ErrStageChanged
		}
		sub, err := parent.open(dir, name)
		if err != nil {
			return err
		}
		defer sub.Close()
		return parent.copyMember(ctx, sub, rest, m, r, buf, ops)
	}
	child := &stageNode{size: m.file.Size}
	if m.dir {
		if err := child.makeDir(dir, name); err != nil {
			return err
		}
		n.children[name] = child
		return nil
	}
	f, err := os.OpenFile(stagedChild(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return ErrStageConflict
	}
	child.info, err = f.Stat()
	if err != nil {
		f.Close()
		return ErrStageCleanup
	}
	n.children[name] = child
	if !child.safe(dir, child.info) {
		f.Close()
		return ErrStageConflict
	}
	digest := sha256.New()
	size, copyErr := io.CopyBuffer(io.MultiWriter(f, digest), io.LimitReader(&input{ctx: ctx, reader: r}, child.size), buf)
	if copyErr == nil && size == child.size {
		copyErr = ops.sync(f)
	}
	closeErr := f.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if copyErr != nil || closeErr != nil || size != child.size {
		return ErrIO
	}
	copy(child.digest[:], digest.Sum(nil))
	return nil
}

// Only remove files we created and can still identify. A replacement,
// unexpected file or directory is never recursively deleted.
func (n *stageNode) remove(parent *os.File, name string) bool {
	if !n.matches(parent, name) {
		return false
	}
	if n.children != nil {
		dir, err := n.open(parent, name)
		if err != nil {
			return false
		}
		ok := true
		for leaf, node := range n.children {
			if !node.remove(dir, leaf) {
				ok = false
			}
		}
		dir.Close()
		if !ok {
			return false
		}
	}
	return n.matches(parent, name) && os.Remove(stagedChild(parent, name)) == nil
}

func (tree *stageNode) readback(ctx context.Context, dir *os.File, plan Plan, ops stageOps) (StageReceipt, error) {
	// Same framing and sorted recursion as internal/release/artifact_linux.go.
	h := sha256.New()
	io.WriteString(h, "noust-static-v1\x00")
	if err := tree.verify(ctx, dir, "", h, ops); err != nil {
		return StageReceipt{}, err
	}
	return StageReceipt{Plan: plan, ReleaseSHA256: hex.EncodeToString(h.Sum(nil)), IndexBytes: tree.children["index.html"].size}, nil
}

func (n *stageNode) verify(ctx context.Context, dir *os.File, prefix string, h hash.Hash, ops stageOps) error {
	if err := ops.sync(dir); err != nil {
		return ErrIO
	}
	names, err := dir.Readdirnames(len(n.children) + 1)
	if (err != nil && err != io.EOF) || len(names) != len(n.children) {
		return ErrStageChanged
	}
	sort.Strings(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := n.children[name]
		if child == nil {
			return ErrStageChanged
		}
		f, err := child.open(dir, name)
		if err != nil {
			return err
		}
		path := prefix + name
		if child.children != nil {
			fmt.Fprintf(h, "D%s\x00", path)
			err = child.verify(ctx, f, path+"/", h, ops)
		} else {
			fmt.Fprintf(h, "F%s\x00%d\x00", path, child.size)
			digest := sha256.New()
			size, readErr := io.Copy(io.MultiWriter(h, digest), io.LimitReader(&input{ctx: ctx, reader: f}, child.size+1))
			if readErr != nil || size != child.size || !bytes.Equal(digest.Sum(nil), child.digest[:]) {
				err = ErrStageChanged
			}
		}
		closeErr := f.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if closeErr != nil || !child.intact(dir, name) {
			return ErrStageChanged
		}
	}
	return nil
}
