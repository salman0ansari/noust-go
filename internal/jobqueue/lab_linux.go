// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const (
	dbName       = "static-jobs.sqlite3"
	marker       = ".noust-static-job-lab-v1"
	pairedMarker = ".noust-static-job-lab-v2"
	maxBytes     = 16 << 20
)

// Init accepts only a NEW directory in an existing owner-only parent.
// The fixed file name, independent brand and marker are unrelated to the
// viewer, live inventory and snapshot editing workspaces.
func Init(ctx context.Context, root string, owner Owner, limits Limits) (*Queue, error) {
	limits = limits.defaults()
	if !limits.valid() {
		return nil, ErrInvalid
	}
	return open(ctx, root, owner, limits, true, nil)
}

// Open exclusively resumes a previously initialized synthetic lab. It
// atomically marks orphaned pending/running jobs as failed before returning.
// No later call will auto-claim, replay or execute such jobs.
func Open(ctx context.Context, root string, owner Owner) (*Queue, error) {
	return open(ctx, root, owner, Limits{}, false, nil)
}

func private(dir string) bool {
	if !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir || len(dir) > 3900 ||
		strings.ContainsAny(dir, "\x00\n\r") || os.Geteuid() == 0 || os.Geteuid() != os.Getuid() {
		return false
	}
	uid := uint32(os.Geteuid())
	for p := dir; p != "/"; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			return false
		}
		u := fi.Sys().(*syscall.Stat_t).Uid
		if p == dir && (u != uid || fi.Mode() != os.ModeDir|0700) {
			return false
		}
		if u != uid && u != 0 {
			return false
		}
		if fi.Mode().Perm()&0022 != 0 && !(u == 0 && fi.Mode()&os.ModeSticky != 0) {
			return false
		}
	}
	return true
}

func regular(path string, mode os.FileMode) (os.FileInfo, bool) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode() != mode || fi.Size() > maxBytes {
		return nil, false
	}
	st := fi.Sys().(*syscall.Stat_t)
	return fi, st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

func prefix(path string, mode os.FileMode, buf []byte) bool {
	fi, ok := regular(path, mode)
	if !ok || fi.Size() < int64(len(buf)) || mode == 0400 && fi.Size() != int64(len(buf)) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	other, err := f.Stat()
	if err != nil || !os.SameFile(fi, other) {
		return false
	}
	_, err = io.ReadFull(f, buf)
	return err == nil
}

func brand(root string, owner Owner, l Limits) string { return brandFor(root, owner, l, "NJQ1") }

func brandFor(root string, owner Owner, l Limits, profile string) string {
	dir, err := os.Lstat(root)
	db, ok := regular(filepath.Join(root, dbName), 0600)
	if err != nil || !ok {
		return ""
	}
	d, f := dir.Sys().(*syscall.Stat_t), db.Sys().(*syscall.Stat_t)
	text := fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%d:%d", d.Uid, d.Dev, d.Ino, f.Dev, f.Ino,
		owner.ProjectID, owner.EnvironmentID, l.MaxConcurrentBuilds, l.QueueLimit)
	return fmt.Sprintf("%s %d %d %x\n", profile, l.MaxConcurrentBuilds, l.QueueLimit, sha256.Sum256([]byte(text)))
}

func (q *Queue) pinned() bool {
	root := q.root
	if q.freeze {
		parent, err := protectedpath.OpenPinnedParent(root, q.timedParent)
		if err != nil {
			return false
		}
		defer parent.Close()
		held, e1 := q.dir.Stat()
		named, e2 := os.Lstat(protectedChild(parent, filepath.Base(root)))
		if e1 != nil || e2 != nil || !os.SameFile(held, named) || q.limits != (Limits{1, 1}) {
			return false
		}
	}
	if !private(root) || !private(filepath.Dir(root)) {
		return false
	}
	current, err := os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer current.Close()
	names, err := current.Readdirnames(3)
	if err != nil || len(names) != 2 {
		return false
	}
	// Exactly the two regular files below: no SQLite sidecars, nested
	// workspaces, other databases, symlinks or unrelated files.
	if q.binding == "" || brandFor(root, q.owner, q.limits, q.format()) != q.binding {
		return false
	}
	mark := make([]byte, len(q.binding))
	return prefix(filepath.Join(root, q.markerName()), 0400, mark) && string(mark) == q.binding
}

func (q *Queue) readMarker() bool {
	root := q.root
	p := filepath.Join(root, q.markerName())
	info, ok := regular(p, 0400)
	if !ok || info.Size() < 1 || info.Size() > 256 {
		return false
	}
	data := make([]byte, info.Size())
	if !prefix(p, 0400, data) {
		return false
	}
	q.binding = string(data)
	n, err := fmt.Sscanf(q.binding, q.format()+" %d %d", &q.limits.MaxConcurrentBuilds, &q.limits.QueueLimit)
	if err != nil || n != 2 || !q.limits.valid() || !q.pinned() {
		return false
	}
	// Verify the application and schema header before asking SQLite to
	// open anything. Reject WAL mode or an incomplete header.
	var h [100]byte
	return prefix(filepath.Join(root, dbName), 0600, h[:]) &&
		string(h[:16]) == "SQLite format 3\x00" && h[18] == 1 && h[19] == 1 &&
		binary.BigEndian.Uint32(h[60:64]) == q.formatVersion() && string(h[68:72]) == q.format()
}

func newFile(path string, mode os.FileMode, data string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return ErrLab
	}
	if _, err = f.WriteString(data); err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil {
		return ErrLab
	}
	return nil
}

func open(ctx context.Context, root string, owner Owner, limits Limits, create bool, pair *PairIdentity) (*Queue, error) {
	return openProfile(ctx, root, owner, limits, create, pair, false)
}

func openProfile(ctx context.Context, root string, owner Owner, limits Limits, create bool, pair *PairIdentity, freeze bool) (*Queue, error) {
	return openLedger(ctx, root, owner, limits, create, pair, freeze, nil)
}

func openLedger(ctx context.Context, root string, owner Owner, limits Limits, create bool, pair *PairIdentity, freeze bool, timed *timedProfile) (*Queue, error) {
	if ctx == nil || freeze && pair == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if owner.ProjectID <= 0 || owner.EnvironmentID <= 0 {
		return nil, ErrInvalid
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || strings.ContainsAny(root, "\x00\n\r") ||
		len(root) > 3900 || !private(filepath.Dir(root)) {
		return nil, ErrLab
	}
	// A subdirectory would invalidate an existing dedicated lab. Do
	// not create it or allow an existing lab as the parent.
	for _, m := range []string{marker, pairedMarker} {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(root), m)); !os.IsNotExist(err) {
			return nil, ErrLab
		}
	}
	name := root
	var expected protectedpath.ParentPin
	if timed != nil {
		expected = timed.parent
	}
	var parent *os.File
	if freeze {
		// Fence every ancestor in both marker families before the first
		// mutation, then use the descriptor we actually checked for mkdir.
		var err error
		parent, err = protectedpath.OpenPinnedParent(root, expected)
		if err != nil {
			return nil, ErrLab
		}
		defer parent.Close()
		name = protectedChild(parent, filepath.Base(root))
	}
	if create && os.Mkdir(name, 0700) != nil {
		return nil, ErrLab
	}
	if !private(root) {
		return nil, ErrLab
	}
	dir, err := os.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrLab
	}
	q := &Queue{dir: dir, root: root, freeze: freeze, gate: make(chan struct{}, 1), owner: owner, limits: limits, now: time.Now, pair: pair, timedParent: expected}
	if timed != nil {
		q.timedClock, q.managed = timed.clock, timed.managed
	}
	ready := false
	defer func() {
		if !ready {
			q.Close()
		}
	}()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrLocked
	}
	path := filepath.Join(root, dbName)
	mark := filepath.Join(root, q.markerName())
	if freeze {
		path, mark = protectedChild(dir, dbName), protectedChild(dir, q.markerName())
	}
	if create {
		if newFile(path, 0600, "") != nil {
			return nil, ErrLab
		}
		q.binding = brandFor(root, owner, limits, q.format())
		if q.binding == "" {
			return nil, ErrLab
		}
	} else if !q.readMarker() {
		return nil, ErrLab
	}
	if err := q.connect(ctx, path); err != nil {
		return nil, safe(ctx, err)
	}
	if create {
		if err := q.initialize(ctx, timed); err != nil {
			return nil, safe(ctx, err)
		}
		if newFile(mark, 0400, q.binding) != nil || dir.Sync() != nil || parent != nil && parent.Sync() != nil {
			return nil, ErrLab
		}
	}
	if q.pair != nil {
		if err := q.openPairIdentity(ctx); err != nil {
			return nil, err
		}
	} else if err := q.recover(ctx); err != nil {
		return nil, err
	}
	ready = true
	return q, nil
}
