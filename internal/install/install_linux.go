// SPDX-License-Identifier: AGPL-3.0-or-later

// Package install prepares a private Linux preview, without running it.
// A prefix contains a marker, one immutable directory per executable digest,
// and exactly one active relative symlink named bin.
package install

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxVersions = 16

type Request struct {
	Action, Prefix, SHA256, Binary, Expect string
}

func validPin(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (r Request) valid() bool {
	if !absolute(r.Prefix) || !validPin(r.SHA256) {
		return false
	}
	switch r.Action {
	case "install":
		return absolute(r.Binary) && r.Expect == ""
	case "verify":
		return r.Binary == "" && r.Expect == ""
	case "upgrade":
		return absolute(r.Binary) && validPin(r.Expect)
	case "rollback":
		return r.Binary == "" && validPin(r.Expect)
	}
	return false
}

// Apply performs exactly one local operation. A lost response may follow a
// successful rename; verify with the target pin before retrying a switch.
func Apply(r Request) error { return apply(r, nil) }

func apply(r Request, beforeSwitch func() error) error {
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		return errors.New("run as an ordinary user")
	}
	if !r.valid() {
		return errors.New("invalid action, absolute path or lowercase SHA-256 pin")
	}
	parent, err := parentOf(r.Prefix, true)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock private parent: %w", err)
	}
	name := filepath.Base(r.Prefix)
	current := ""
	known := make(map[string]bool)
	var root *os.File
	if r.Action == "install" {
		if _, err := os.Lstat(at(parent, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("prefix must not exist")
		}
	} else {
		root, err = open(parent, name, os.ModeDir|0700)
		if err != nil {
			return err
		}
		defer root.Close()
		current, known, err = inspect(root, r.Prefix)
		if err != nil {
			return err
		}
		if r.Action == "verify" {
			if current != r.SHA256 {
				return errors.New("active digest differs from pin")
			}
			return nil
		}
		if r.Action == "rollback" && !known[r.SHA256] {
			return errors.New("unknown rollback target")
		}
		if current != r.Expect {
			if r.Action == "rollback" && current == r.SHA256 && known[r.Expect] {
				return nil
			}
			return errors.New("stale expected digest")
		}
		if !known[r.SHA256] && len(known) >= maxVersions {
			return errors.New("version limit reached; use a fresh prefix")
		}
	}

	// Stage in a new sibling under the same locked private parent. Crashing
	// before publication can leave a sibling, never a partial active version.
	stagePath, err := os.MkdirTemp(at(parent, "."), ".noust-stage-")
	if err != nil {
		return err
	}

	stage, err := open(parent, filepath.Base(stagePath), os.ModeDir|0700)
	if err != nil {
		_ = os.Remove(stagePath)
		return err
	}
	defer stage.Close()
	defer func() {
		if stagePath != "" && same(stage, stagePath) {
			discardStage(stage, stagePath, r.SHA256)
		}
	}()
	if root == nil {
		root = stage
	}
	id, err := identity(root, r.Prefix)
	if err != nil {
		return err
	}
	if r.Action == "install" {
		if err := create(stage, marker, 0400, strings.NewReader(id)); err != nil {
			return err
		}
		if err := exact(stage, marker, id); err != nil {
			return err
		}
	}

	if r.Binary != "" {
		if err := prepare(stage, id, r.Binary, r.SHA256); err != nil {
			return err
		}
	}
	if current == r.SHA256 {
		return nil
	}
	if err := os.Symlink(r.SHA256, at(stage, "bin")); err != nil {
		return err
	}
	if err := stage.Sync(); err != nil {
		return err
	}
	if r.Action != "install" && !known[r.SHA256] {
		if err := publish(stage, r.SHA256, root, r.SHA256); err != nil {
			return err
		}
		if err := root.Sync(); err != nil {
			return err
		}
	}
	if beforeSwitch != nil {
		if err := beforeSwitch(); err != nil {
			return err
		}
	}
	if !sameParent(parent, r.Prefix) || !same(stage, stagePath) {
		return errUnsafe
	}
	// Publish a whole fresh tree, or replace just the known current symlink.
	if r.Action == "install" {
		if err := publish(parent, filepath.Base(stagePath), parent, name); err != nil {
			return err
		}
		stagePath = ""
	} else {
		link, err := activeLink(root)
		if err != nil || link != current || !same(root, at(parent, name)) {
			return errors.New("active link changed before switch")
		}
		if err := os.Rename(at(stage, "bin"), at(root, "bin")); err != nil {
			return err
		}
		if err := root.Sync(); err != nil {
			return err
		}
	}
	return parent.Sync()
}

func discardStage(stage *os.File, path, pin string) {
	// No recursive deletion or traversal of user-provided symlinks.
	if version, err := open(stage, pin, os.ModeDir|0700); err == nil {
		_ = os.Remove(at(version, binary))
		_ = os.Remove(at(version, receipt))
		version.Close()
		_ = os.Remove(at(stage, pin))
	}
	_ = os.Remove(at(stage, marker))
	_ = os.Remove(at(stage, "bin"))
	_ = os.Remove(path)
}

func identity(root *os.File, prefix string) (string, error) {
	info, err := root.Stat()
	if err != nil {
		return "", err
	}
	s := stat(info)
	return fmt.Sprintf("noust-go-install-v1 %d:%d:%d %x\n", s.Uid, s.Dev, s.Ino, sha256.Sum256([]byte(prefix))), nil
}

func activeLink(root *os.File) (string, error) {
	path := at(root, "bin")
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 || stat(info).Uid != uint32(os.Geteuid()) || stat(info).Nlink != 1 {
		return "", errUnsafe
	}
	pin, err := os.Readlink(path)
	if err != nil || !validPin(pin) {
		return "", errors.New("invalid active link")
	}
	return pin, nil
}

func inspect(root *os.File, prefix string) (string, map[string]bool, error) {
	id, err := identity(root, prefix)
	if err != nil {
		return "", nil, err
	}
	if err := exact(root, marker, id); err != nil {
		return "", nil, err
	}
	current, err := activeLink(root)
	if err != nil {
		return "", nil, err
	}
	entries, err := root.Readdirnames(maxVersions + 3)
	if err != nil || len(entries) > maxVersions+2 {
		return "", nil, errors.New("invalid prefix contents")
	}
	known := make(map[string]bool)
	for _, name := range entries {
		if name == marker || name == "bin" {
			continue
		}
		if !validPin(name) {
			return "", nil, errors.New("unmanaged prefix content")
		}
		if err := verifyVersion(root, id, name); err != nil {
			return "", nil, err
		}
		known[name] = true
	}
	if !known[current] {
		return "", nil, errors.New("missing active version")
	}
	return current, known, nil
}

func prepare(stage *os.File, id, source, pin string) error {
	dir, err := parentOf(source, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := open(dir, filepath.Base(source), 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.Mkdir(at(stage, pin), 0700); err != nil {
		return err
	}
	dst, err := open(stage, pin, os.ModeDir|0700)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := create(dst, binary, 0500, io.LimitReader(f, maxBytes+1)); err != nil {
		return err
	}
	if err := create(dst, receipt, 0400, strings.NewReader(id+pin+"\n")); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	return verifyVersion(stage, id, pin)
}

func verifyVersion(root *os.File, id, pin string) error {
	dir, err := open(root, pin, os.ModeDir|0700)
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(3)
	if err != nil || len(names) != 2 {
		return errors.New("unexpected version contents")
	}
	if err := exact(dir, receipt, id+pin+"\n"); err != nil {
		return err
	}
	f, err := open(dir, binary, 0500)
	if err != nil {
		return err
	}
	defer f.Close()
	return checkBinary(f, pin)
}
