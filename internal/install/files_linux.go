// SPDX-License-Identifier: AGPL-3.0-or-later

package install

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	marker   = ".noust-go-install-v1"
	binary   = "noust-go"
	receipt  = "receipt"
	maxBytes = 128 << 20
)

var errUnsafe = errors.New("unsafe path, ownership, file type, link, permissions or mount")

func absolute(s string) bool {
	return len(s) <= 4000 && filepath.IsAbs(s) && s != "/" && filepath.Clean(s) == s &&
		!strings.ContainsRune(s, 0)
}

// Keep parents pinned like internal/release. Every child name is a single
// component, not an arbitrary path. A private local filesystem and a trusted
// user are required; flock serializes cooperating writers, not a hostile UID.
func at(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

func stat(info os.FileInfo) *syscall.Stat_t { return info.Sys().(*syscall.Stat_t) }

func parentOf(path string, private bool) (*os.File, error) {
	dir, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(filepath.Dir(path)[1:], "/") {
		if name == "" {
			break
		}
		next, err := os.OpenFile(at(dir, name), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		dir.Close()
		if err != nil {
			return nil, errUnsafe
		}
		dir = next
		info, err := dir.Stat()
		if err != nil {
			dir.Close()
			return nil, err
		}
		owner := stat(info).Uid
		sticky := owner == 0 && info.Mode()&os.ModeSticky != 0
		if owner != 0 && owner != uint32(os.Geteuid()) || !sticky && info.Mode().Perm()&0022 != 0 {
			dir.Close()
			return nil, errUnsafe
		}
		// Do not turn an existing installation or rehearsal into a new prefix.
		for _, reserved := range []string{marker, ".noust-go-static-v1", ".noust-snapshot-v1", ".noust-static-job-lab-v1"} {
			if _, err := os.Lstat(at(dir, reserved)); !errors.Is(err, os.ErrNotExist) {
				dir.Close()
				return nil, errors.New("nested managed directory")
			}
		}
	}
	info, err := dir.Stat()
	if err != nil || private && (stat(info).Uid != uint32(os.Geteuid()) || info.Mode() != os.ModeDir|0700) {
		dir.Close()
		return nil, errors.New("prefix needs a private 0700 parent owned by this user")
	}
	if private {
		for _, name := range []string{"sessions.bin", "access-fixture.db"} {
			if _, err := os.Lstat(at(dir, name)); !errors.Is(err, os.ErrNotExist) {
				dir.Close()
				return nil, errors.New("private state parent is not an install workspace")
			}
		}
	}
	return dir, nil
}

// Linux renameat2(RENAME_NOREPLACE), following internal/backupgo. Go 1.23
// lacks a portable wrapper. No fallback may replace even an empty directory.
func publish(src *os.File, from string, dst *os.File, to string) error {
	var trap uintptr
	switch runtime.GOARCH {
	case "amd64":
		trap = 316
	case "arm64":
		trap = 276
	default:
		return errors.New("unsupported Linux architecture")
	}
	a, err := syscall.BytePtrFromString(from)
	if err != nil {
		return err
	}
	b, err := syscall.BytePtrFromString(to)
	if err != nil {
		return err
	}
	const noReplace = 1
	_, _, errno := syscall.Syscall6(trap, src.Fd(), uintptr(unsafe.Pointer(a)), dst.Fd(), uintptr(unsafe.Pointer(b)), noReplace, 0)
	runtime.KeepAlive(src)
	runtime.KeepAlive(dst)
	if errno != 0 {
		return fmt.Errorf("cannot publish without replacing a path: %w", errno)
	}
	return nil
}

func sameParent(parent *os.File, prefix string) bool {
	again, err := parentOf(prefix, true)
	if err != nil {
		return false
	}
	defer again.Close()
	before, err := parent.Stat()
	after, err2 := again.Stat()
	return err == nil && err2 == nil && os.SameFile(before, after)
}

func same(file *os.File, path string) bool {
	before, err := file.Stat()
	after, err2 := os.Lstat(path)
	return err == nil && err2 == nil && os.SameFile(before, after)
}

func open(dir *os.File, name string, mode os.FileMode) (*os.File, error) {
	path := at(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	parent, err := dir.Stat()
	if err != nil || stat(info).Uid != uint32(os.Geteuid()) || stat(info).Dev != stat(parent).Dev {
		return nil, errUnsafe
	}
	flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if mode.IsDir() {
		flags |= syscall.O_DIRECTORY
	}
	// Only the source binary (mode zero) may have ordinary read/execute
	// bits for other users. Never open a device, FIFO or a linked file.
	if mode == 0 {
		if !info.Mode().IsRegular() || info.Mode()&^0755 != 0 || info.Mode()&0500 != 0500 {
			return nil, errUnsafe
		}
	} else if info.Mode() != mode {
		return nil, errUnsafe
	}
	if !mode.IsDir() && stat(info).Nlink != 1 {
		return nil, errUnsafe
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(info, after) || after.Mode() != info.Mode() ||
		stat(after).Uid != stat(info).Uid || stat(after).Nlink != stat(info).Nlink {
		f.Close()
		return nil, errUnsafe
	}
	return f, nil
}

func create(dir *os.File, name string, mode os.FileMode, input io.Reader) error {
	out, err := os.OpenFile(at(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, input)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

func exact(dir *os.File, name, expected string) error {
	f, err := open(dir, name, 0400)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
	if err != nil || string(data) != expected {
		return errors.New("installation receipt mismatch")
	}
	return nil
}

func checkBinary(f *os.File, pin string) error {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxBytes+1))
	if err != nil || n == 0 || n > maxBytes || hex.EncodeToString(h.Sum(nil)) != pin {
		return errors.New("binary size or SHA-256 mismatch")
	}
	// The caller's trusted digest establishes identity. Go metadata only
	// catches packaging mistakes; it is not a signature or an authenticity check.
	b, err := buildinfo.Read(f)
	if err != nil || b.Path != "github.com/salman0ansari/noust-go/cmd/noust-go" {
		return errors.New("not a noust-go command build")
	}
	settings := make(map[string]string)
	for _, s := range b.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != runtime.GOARCH ||
		settings["CGO_ENABLED"] != "1" || settings["-buildmode"] != "exe" && settings["-buildmode"] != "pie" {
		return errors.New("need a native Linux executable built with CGO for SQLite")
	}
	return nil
}
