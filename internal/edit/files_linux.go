// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const (
	marker                  = ".noust-snapshot-v1"
	upgradeCopyMarker       = ".noust-upgrade-copy-v1"
	maxBytes          int64 = 32 << 20
	maxBackups              = 16
	maxTotal          int64 = 128 << 20
)

func info(fi os.FileInfo) *syscall.Stat_t { return fi.Sys().(*syscall.Stat_t) }

// An owner-private directory is mandatory at every working boundary. Check
// all ancestors too; a root-owned sticky /tmp is allowed as an ancestor.
// This is not protection against an untrusted process running as this UID.
func privateDir(path string, managed bool) error {
	if !pathArgument(path) || os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		return errPath
	}
	for p := path; p != "/"; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			return errPath
		}
		uid := info(fi).Uid
		if p == path && (uid != uint32(os.Geteuid()) || fi.Mode() != os.ModeDir|0700) {
			return errPath
		}
		if uid != 0 && uid != uint32(os.Geteuid()) {
			return errPath
		}
		if fi.Mode().Perm()&0022 != 0 && !(uid == 0 && fi.Mode()&os.ModeSticky != 0) {
			return errPath
		}
		if !managed {
			for _, reserved := range []string{marker, upgradeCopyMarker} {
				if _, err := os.Lstat(filepath.Join(p, reserved)); !errors.Is(err, os.ErrNotExist) {
					return errPath
				}
			}
		}
	}
	return nil
}

func locked(root string) (*os.File, error) {
	if privateDir(root, true) != nil {
		return nil, errPath
	}
	dir, err := os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errPath
	}
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		dir.Close()
		return nil, errLocked
	}
	return dir, nil
}

func entries(dir string, max int) ([]string, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errPath
	}
	defer f.Close()
	names, err := f.Readdirnames(max + 1)
	if (err != nil && err != io.EOF) || len(names) > max {
		return nil, errPath
	}
	slices.Sort(names)
	return names, nil
}

func only(dir string, names ...string) bool {
	actual, err := entries(dir, len(names))
	slices.Sort(names)
	return err == nil && slices.Equal(actual, names)
}

func privateFile(path string, mode os.FileMode) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode() != mode || !fi.Mode().IsRegular() || info(fi).Uid != uint32(os.Geteuid()) || info(fi).Nlink != 1 || fi.Size() < 1 || fi.Size() > maxBytes {
		return nil, errPath
	}
	return fi, nil
}

func same(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Copy from one private, regular, stable file. Compare the opened descriptor
// with the name before and after reading. A digest is taken over all bytes,
// never the on-disk pathname or a serialization of the database.
func stream(ctx context.Context, path string, mode os.FileMode, out io.Writer) (string, error) {
	return streamBound(ctx, path, mode, maxBytes, out)
}

func streamBound(ctx context.Context, path string, mode os.FileMode, limit int64, out io.Writer) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	before, err := privateFile(path, mode)
	if err != nil || before.Size() > limit {
		return "", errPath
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errPath
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !same(before, opened) {
		return "", errPath
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(hash, out), io.LimitReader(f, limit+1))
	if err != nil || n != before.Size() {
		return "", errPublish
	}
	after, err := privateFile(path, mode)
	if err != nil || !same(before, after) {
		return "", errPath
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copyPinned(ctx context.Context, src, dst, pin string, mode os.FileMode) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errPublish
	}
	got, err := stream(ctx, src, mode, f)
	if err == nil && got != pin {
		err = errPin
	}
	if err == nil && f.Sync() != nil {
		err = errPublish
	}
	if f.Close() != nil && err == nil {
		err = errPublish
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

func syncDir(path string) error {
	d, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return errPublish
	}
	defer d.Close()
	if d.Sync() != nil {
		return errPublish
	}
	return nil
}

// Bind the workspace marker to all three directory identities, not just a
// recognizable name. A copied directory tree is not a workspace. Import a
// separately pinned copy instead. Nothing here authenticates an adversarial
// owner; the purpose is to detect a misplaced generation or accidental swap.
func binding(root string) (string, error) {
	var b string
	var dev uint64
	for i, name := range []string{"", "state", "backups"} {
		dir := filepath.Join(root, name)
		if privateDir(dir, true) != nil {
			return "", errPath
		}
		fi, err := os.Lstat(dir)
		if err != nil {
			return "", errPath
		}
		s := info(fi)
		if i == 0 {
			dev = s.Dev
		}
		if s.Dev != dev {
			return "", errPath
		}
		b += fmt.Sprintf("%x:%x:%x/", s.Dev, s.Ino, s.Uid)
	}
	return b, nil
}

func noSidecars(path string) bool {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}
