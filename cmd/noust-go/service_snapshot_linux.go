// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/state"
)

// The CLI serves a trusted operator's standalone copy. Check the path top
// down so a symlink or an untrusted parent stops the walk. Like state.Open
// this requires no writers or replacements by the same UID during the read.
func serviceFiles(dir string) ([3]os.FileInfo, error) {
	var files [3]os.FileInfo
	if !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir ||
		os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return files, state.ErrSnapshot
	}
	uid := uint32(os.Getuid())
	parts := strings.Split(dir[1:], "/")
	leaf := len(parts) - 1
	path := "/"
	for i, part := range append(parts, "state", "noust.db") {
		path = filepath.Join(path, part)
		fi, err := os.Lstat(path)
		if err != nil {
			return files, state.ErrSnapshot
		}
		st := fi.Sys().(*syscall.Stat_t)
		switch {
		case i < leaf:
			if !fi.IsDir() || (st.Uid != 0 && st.Uid != uid) ||
				(fi.Mode().Perm()&0022 != 0 && !(st.Uid == 0 && fi.Mode()&os.ModeSticky != 0)) {
				return files, state.ErrSnapshot
			}
			continue
		case st.Uid != uid:
			return files, state.ErrSnapshot
		case i == leaf+2:
			if (fi.Mode() != 0400 && fi.Mode() != 0600) || st.Nlink != 1 {
				return files, state.ErrSnapshot
			}
		case fi.Mode() != os.ModeDir|0700:
			return files, state.ErrSnapshot
		}
		files[i-leaf] = fi
	}
	return files, nil
}

// ownedSnapshot is shared by recorded services and domain drill history.
func ownedSnapshot() (*state.Store, error) {
	dir := os.Getenv("NOUST_DATA_DIR")
	before, err := serviceFiles(dir)
	if err != nil {
		return nil, err
	}
	db, err := state.Open(filepath.Join(dir, "state", "noust.db"))
	if err != nil {
		return nil, err
	}
	after, err := serviceFiles(dir)
	for i := range before {
		if err != nil || !os.SameFile(before[i], after[i]) {
			db.Close()
			return nil, state.ErrSnapshot
		}
	}
	return db, nil
}
