// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

// Package protectedpath confines the new inert protected fixture format.
// It is not used by the established v1/v2 openers.
package protectedpath

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var ErrParent = errors.New("protected identity requires an unmanaged private fixture parent")

var reserved = [...]string{
	".noust-static-job-lab-v1", ".noust-static-job-lab-v2",
	".noust-go-static-v1", ".noust-go-static-pair-v2",
	".noust-snapshot-v1", ".noust-upgrade-copy-v1", ".noust-go-install-v1",
}

// OpenParent checks the prospective spelling as well as all ancestors. A
// reserved marker of any type is sufficient to fence its entire subtree.
// The returned descriptor, not an unchecked pathname, is for new children.
func OpenParent(target string) (*os.File, error) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || len(target) > 3900 ||
		!strings.HasPrefix(target, "/tmp/") || filepath.Clean(target) != target ||
		strings.ContainsAny(target, "\x00\n\r\\") || slices.Contains(reserved[:], filepath.Base(target)) ||
		strings.HasPrefix(filepath.Base(target), ".") || len(filepath.Base(target)) > 255 {
		return nil, ErrParent
	}
	fd, err := os.Open("/")
	if err != nil {
		return nil, ErrParent
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Dir(target), "/"), "/")
	for i, name := range parts {
		next, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d/%s", fd.Fd(), name),
			os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		fd.Close()
		if err != nil {
			return nil, ErrParent
		}
		fi, err := next.Stat()
		if err != nil {
			next.Close()
			return nil, ErrParent
		}
		mode := fi.Mode()
		uid := fi.Sys().(*syscall.Stat_t).Uid
		own := uid == uint32(os.Geteuid())
		stickyTmp := i == 0 && uid == 0 && mode&os.ModeSticky != 0
		last := i+1 == len(parts)
		if !fi.IsDir() || !own && uid != 0 || mode&(os.ModeSetuid|os.ModeSetgid) != 0 ||
			mode.Perm()&0022 != 0 && !stickyTmp || last && (!own || mode != os.ModeDir|0700) {
			next.Close()
			return nil, ErrParent
		}
		for _, marker := range reserved {
			if _, err := os.Lstat(fmt.Sprintf("/proc/self/fd/%d/%s", next.Fd(), marker)); !os.IsNotExist(err) {
				next.Close()
				return nil, ErrParent
			}
		}
		fd = next
	}
	return fd, nil
}
