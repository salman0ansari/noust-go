// SPDX-License-Identifier: AGPL-3.0-or-later

package protectedpath

import (
	"os"
	"syscall"
)

// ParentPin identifies an already-held fixture directory, not an access
// grant. Its zero value leaves older private fixture callers unbound.
type ParentPin struct {
	active     bool
	dev, inode uint64
	uid        uint32
}

// CaptureParent pins the identity of a private, already-open directory.
func CaptureParent(dir *os.File) (ParentPin, error) {
	if dir == nil {
		return ParentPin{}, ErrParent
	}
	i, err := dir.Stat()
	if err != nil || i.Mode() != os.ModeDir|0700 || os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		return ParentPin{}, ErrParent
	}
	s := i.Sys().(*syscall.Stat_t)
	if s.Uid != uint32(os.Geteuid()) {
		return ParentPin{}, ErrParent
	}
	return ParentPin{active: true, dev: uint64(s.Dev), inode: uint64(s.Ino), uid: s.Uid}, nil
}

// OpenPinnedParent checks the same descriptor all subsequent child opens
// or mutations must use. A replacement with the same pathname is refused.
func OpenPinnedParent(target string, expected ParentPin) (*os.File, error) {
	parent, err := OpenParent(target)
	if err != nil {
		return nil, err
	}
	if expected.active {
		got, err := CaptureParent(parent)
		if err != nil || got != expected {
			parent.Close()
			return nil, ErrParent
		}
	}
	return parent, nil
}
