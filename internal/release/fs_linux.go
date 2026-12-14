// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Linux procfs is used only as an alias for an already-open directory.
// All callers pass one validated child name, never a user-supplied path.
// Holding the descriptor pins the parent even if the tree is renamed.
func child(parent *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", parent.Fd(), name)
}

func validPath(path string) bool {
	return len(path) <= 4095 && filepath.IsAbs(path) && path != "/" &&
		filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}

func overlap(a, b string) bool {
	return strings.HasPrefix(a+"/", b+"/") || strings.HasPrefix(b+"/", a+"/")
}

var errUnsafe = errors.New("unsafe path, file type, ownership, link or permissions")

// Walk from / one descriptor at a time. A sticky, root-owned directory such
// as /tmp may be an ancestor, not a fixture root or source.
func walk(path string, allowRoot bool) (*os.File, error) {
	dir, err := os.Open("/")
	if err != nil || path == "/" {
		return dir, err
	}
	parts := strings.Split(path[1:], "/")
	for i, name := range parts {
		next, err := os.OpenFile(child(dir, name), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		dir.Close()
		if err != nil {
			return nil, errUnsafe
		}
		fi, err := next.Stat()
		if err != nil {
			next.Close()
			return nil, err
		}
		uid := fi.Sys().(*syscall.Stat_t).Uid
		sticky := uid == 0 && fi.Mode()&os.ModeSticky != 0
		if (uid != 0 && uid != uint32(os.Geteuid())) || (!sticky && fi.Mode().Perm()&0022 != 0) {
			next.Close()
			return nil, errUnsafe
		}
		if !allowRoot || i+1 != len(parts) {
			for _, identity := range []string{marker, pairedRootMarker} {
				if _, err := os.Lstat(child(next, identity)); !errors.Is(err, os.ErrNotExist) {
					next.Close()
					return nil, errors.New("cannot nest fixtures or stage from a managed root")
				}
			}
		}
		dir = next
	}
	return dir, nil
}

func safe(fi os.FileInfo, private bool) bool {
	m := fi.Mode()
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || m&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
		return false
	}
	if fi.IsDir() {
		return m.Perm()&0500 == 0500 && (!private || m.Perm() == 0700)
	}
	return m.IsRegular() && st.Nlink == 1 && m.Perm()&0400 != 0 && m.Perm()&0111 == 0 && (!private || m.Perm() == 0600)
}

// Inspect before opening (don't open devices), refuse symlinks, never block
// on a FIFO, then validate identity, ownership and mode again by descriptor.
func openChild(dir *os.File, name string, wantDir, private bool) (*os.File, error) {
	path := child(dir, name)
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.IsDir() != wantDir || !safe(before, private) {
		return nil, errUnsafe
	}
	flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if wantDir {
		flags |= syscall.O_DIRECTORY
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	parent, statErr := dir.Stat()
	if err != nil || statErr != nil || !os.SameFile(before, after) || !safe(after, private) ||
		parent.Sys().(*syscall.Stat_t).Dev != after.Sys().(*syscall.Stat_t).Dev {
		f.Close()
		return nil, errUnsafe
	}
	return f, nil
}

func names(dir *os.File, limit int) ([]string, error) {
	list, err := dir.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(list) > limit {
		return nil, errors.New("directory entry limit exceeded")
	}
	return list, nil
}

func readSmall(dir *os.File, name string) (string, error) {
	f, err := openChild(dir, name, false, true)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil || len(data) > 256 {
		return "", errors.New("cannot read release metadata")
	}
	return string(data), nil
}

func create(dir *os.File, name string, write func(*os.File) error) error {
	path := child(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func put(dir *os.File, name, data string) error {
	return create(dir, name, func(f *os.File) error {
		_, err := io.WriteString(f, data)
		return err
	})
}
