// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstore

import (
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

const (
	current = "sessions.bin"
	pending = "sessions.pending"
)

func stat(fi os.FileInfo) *syscall.Stat_t { return fi.Sys().(*syscall.Stat_t) }

// Require a dedicated, owner-controlled directory. A sticky, root-owned
// temporary ancestor is acceptable. This is not isolation from the same UID.
func private(root string) bool {
	if root == "/" || !filepath.IsAbs(root) || filepath.Clean(root) != root || os.Getuid() != os.Geteuid() {
		return false
	}
	for p := root; p != "/"; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			return false
		}
		uid := stat(fi).Uid
		if p == root && (fi.Mode() != os.ModeDir|0700 || uid != uint32(os.Geteuid())) {
			return false
		}
		if uid != 0 && uid != uint32(os.Geteuid()) ||
			fi.Mode().Perm()&0022 != 0 && !(uid == 0 && fi.Mode()&os.ModeSticky != 0) {
			return false
		}
	}
	return true
}

type directory struct {
	root     string
	dir      *os.File
	identity os.FileInfo
}

func (d directory) stable() bool {
	fi, err := os.Lstat(d.root)
	return err == nil && os.SameFile(fi, d.identity) && private(d.root)
}

func lock(root string, create bool) (directory, error) {
	if !private(root) {
		return directory{}, ErrInvalid
	}
	dir, err := os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return directory{}, ErrInvalid
	}
	fi, err := dir.Stat()
	d := directory{root, dir, fi}
	if err != nil || syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil || !d.stable() {
		dir.Close()
		return directory{}, ErrInvalid
	}
	// An interrupted write leaves a pending intent, even if it contains
	// zero bytes. Never fall back to the older generation in that case.
	names, err := dir.Readdirnames(2)
	if (err != nil && err != io.EOF) || (create && len(names) != 0) ||
		(!create && (len(names) != 1 || names[0] != current)) {
		dir.Close()
		return directory{}, ErrInvalid
	}
	return d, nil
}

func (d directory) open(name string, flags int) (*os.File, error) {
	fd, err := syscall.Openat(int(d.dir.Fd()), name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, ErrInvalid
	}
	return os.NewFile(uintptr(fd), name), nil
}

func owned(fi os.FileInfo) bool {
	return fi.Mode() == 0600 && stat(fi).Uid == uint32(os.Geteuid()) && stat(fi).Nlink == 1
}

// Include directory and file identity, so replacing even a byte-identical
// file or moving a checkpoint under a different owner root fails closed.
func (d directory) revision(fi os.FileInfo, data []byte, n uint64) Revision {
	h := sha256.New()
	h.Write([]byte("noust/session-metadata/v1\x00" + d.root + "\x00"))
	for _, s := range []*syscall.Stat_t{stat(d.identity), stat(fi)} {
		var id [16]byte
		binary.BigEndian.PutUint64(id[:], uint64(s.Dev))
		binary.BigEndian.PutUint64(id[8:], uint64(s.Ino))
		h.Write(id[:])
	}
	h.Write(data)
	return Revision{n, [32]byte(h.Sum(nil))}
}

func (d directory) read(expected Revision, scope [32]byte) (Image, error) {
	named, err := os.Lstat(filepath.Join(d.root, current))
	if err != nil || !owned(named) {
		return Image{}, ErrInvalid
	}
	f, err := d.open(current, os.O_RDONLY)
	if err != nil {
		return Image{}, ErrInvalid
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !owned(before) || !os.SameFile(named, before) || before.Size() < 1 || before.Size() > maxBytes {
		return Image{}, ErrInvalid
	}
	data := make([]byte, before.Size())
	if _, err = io.ReadFull(f, data); err != nil || d.revision(before, data, expected.Sequence) != expected {
		return Image{}, ErrInvalid
	}
	fi, err := os.Lstat(filepath.Join(d.root, current))
	if err != nil || !owned(fi) || !os.SameFile(before, fi) || fi.Size() != before.Size() ||
		!fi.ModTime().Equal(before.ModTime()) || !d.stable() {
		return Image{}, ErrInvalid
	}
	x, err := decode(data, expected.Sequence)
	if err != nil || x.Scope != scope {
		return Image{}, ErrInvalid
	}
	return x, nil
}

// Create initializes a new empty v1 authority in an empty private root.
// It cannot seed a session, reset an existing authority or import a backup.
func Create(root string, scope [32]byte, nowNS int64) (Revision, error) {
	x := Image{Scope: scope, LastNS: nowNS}
	if !x.valid() {
		return Revision{}, ErrInvalid
	}
	d, err := lock(root, true)
	if err != nil {
		return Revision{}, err
	}
	defer d.dir.Close()
	return d.commit(Revision{}, x, nil)
}

// Read verifies a caller-pinned revision and immutable scope. No discovery,
// upgrade or repair is attempted when the input is missing or invalid.
func Read(root string, expected Revision, scope [32]byte) (Image, error) {
	d, err := lock(root, false)
	if err != nil {
		return Image{}, err
	}
	defer d.dir.Close()
	return d.read(expected, scope)
}

// Update invokes apply once inside the exclusive revision check. After the
// intent is synced, a callback or I/O failure deliberately poisons the root:
// an uncertain revocation must not be treated as permission to use old state.
func Update(root string, expected Revision, scope [32]byte, apply func(*Image) error) (Revision, error) {
	if apply == nil || expected.Sequence == math.MaxUint64 {
		return Revision{}, ErrInvalid
	}
	d, err := lock(root, false)
	if err != nil {
		return Revision{}, err
	}
	defer d.dir.Close()
	x, err := d.read(expected, scope)
	if err != nil {
		return Revision{}, err
	}
	return d.commit(expected, x, apply)
}

func (d directory) commit(prev Revision, x Image, apply func(*Image) error) (Revision, error) {
	f, err := d.open(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return Revision{}, ErrInvalid
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !owned(fi) || f.Sync() != nil || d.dir.Sync() != nil {
		return Revision{}, ErrInvalid
	}
	scope, last, serial, gen := x.Scope, x.LastNS, x.Serial, x.Generation
	if apply != nil && (apply(&x) != nil || x.Scope != scope || x.LastNS < last || x.Serial < serial || x.Generation < gen) {
		return Revision{}, ErrInvalid
	}
	data, err := encode(x, prev.Sequence+1)
	if err != nil {
		return Revision{}, err
	}
	if n, err := f.Write(data); err != nil || n != len(data) || f.Sync() != nil {
		return Revision{}, ErrInvalid
	}
	staged, err := os.Lstat(filepath.Join(d.root, pending))
	if err != nil || !owned(staged) || !os.SameFile(staged, fi) || staged.Size() != int64(len(data)) || !d.stable() {
		return Revision{}, ErrInvalid
	}
	if prev.Sequence == 0 {
		if _, err := os.Lstat(filepath.Join(d.root, current)); !os.IsNotExist(err) {
			return Revision{}, ErrInvalid
		}
	} else if _, err = d.read(prev, scope); err != nil {
		return Revision{}, ErrInvalid
	}
	fd := int(d.dir.Fd())
	if syscall.Renameat(fd, pending, fd, current) != nil || d.dir.Sync() != nil {
		return Revision{}, ErrInvalid
	}
	next := d.revision(staged, data, prev.Sequence+1)
	if _, err = d.read(next, scope); err != nil {
		return Revision{}, ErrInvalid
	}
	return next, nil
}
