// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package accesssnapshot

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// The fixture format deliberately excludes unmarked stores and WAL files.
// SQLite will see only this exact bounded, digest-checked byte slice.
const maxBytes = 8 << 20

func ownedRoot(root string) bool {
	if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root || os.Getuid() != os.Geteuid() {
		return false
	}
	for p := root; p != "/"; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			return false
		}
		owner := fi.Sys().(*syscall.Stat_t).Uid
		if p == root && (owner != uint32(os.Geteuid()) || fi.Mode() != os.ModeDir|0700) {
			return false
		}
		// A root-owned sticky ancestor such as /tmp is fine.
		if owner != 0 && owner != uint32(os.Geteuid()) ||
			fi.Mode().Perm()&0022 != 0 && !(owner == 0 && fi.Mode()&os.ModeSticky != 0) {
			return false
		}
	}
	return true
}

func inspect(path string) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil || (fi.Mode() != 0400 && fi.Mode() != 0600) || fi.Size() < 100 || fi.Size() > maxBytes {
		return nil, ErrInvalid
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return nil, ErrInvalid
	}
	for _, suffix := range []string{"-shm", "-wal", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return nil, ErrInvalid
		}
	}
	return fi, nil
}

func fixture(r Request) ([]byte, error) {
	if !ownedRoot(r.Root) {
		return nil, ErrInvalid
	}
	path := filepath.Join(r.Root, Filename)
	before, err := inspect(path)
	if err != nil {
		return nil, ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrInvalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, before) {
		return nil, ErrInvalid
	}
	// Reject an unmarked database before reading any table data.
	var header [100]byte
	if _, err := io.ReadFull(f, header[:]); err != nil ||
		!bytes.Equal(header[:16], []byte("SQLite format 3\x00")) || header[18] != 1 || header[19] != 1 ||
		string(header[68:72]) != "NA43" {
		return nil, ErrInvalid
	}
	data := make([]byte, before.Size())
	copy(data, header[:])
	if _, err := io.ReadFull(f, data[len(header):]); err != nil || sha256.Sum256(data) != r.SHA256 {
		return nil, ErrInvalid
	}
	after, err := inspect(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || !ownedRoot(r.Root) {
		return nil, ErrInvalid
	}
	return data, nil
}
