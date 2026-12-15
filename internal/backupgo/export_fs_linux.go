// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

var exportParent = regexp.MustCompile(`^noust-export-[a-zA-Z0-9_-]{6,64}$`)

type exportDirID struct{ dev, ino uint64 }

type exportLayout struct {
	paths  [3]string // private output parent, static snapshot and release
	chains [3][]exportDirID
}

// Walk all three spellings with no-follow directory descriptors, recording
// every ancestor. Only the output parent descriptor is retained for writes.
// A managed marker can occur only at the leaf of a protected root.
func exportDir(path string, output bool) (*os.File, []exportDirID, error) {
	if len(path) > 4095 || !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path ||
		!utf8.ValidString(path) || strings.Contains(path, "\\") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return nil, nil, ErrExportConflict
	}
	dir, err := os.Open("/")
	if err != nil {
		return nil, nil, ErrIO
	}
	parts := strings.Split(path[1:], "/")
	chain := make([]exportDirID, 0, len(parts))
	for i, name := range parts {
		next, err := os.OpenFile(stagedChild(dir, name), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		dir.Close()
		if err != nil {
			return nil, nil, ErrExportConflict
		}
		last := i+1 == len(parts)
		fi, err := next.Stat()
		// The trusted system prefix of a protected path may include
		// root-owned ancestors. Below /tmp, the export tree is user-owned.
		rootAllowed := !last && (!output || i == 0)
		if err != nil || !allowedDirectory(fi, rootAllowed, last) {
			next.Close()
			return nil, nil, ErrExportConflict
		}
		if output || !last {
			for _, marker := range []string{".noust-go-static-v1", ".noust-go-static-pair-v2", ".noust-snapshot-v1"} {
				if _, err := os.Lstat(stagedChild(next, marker)); !errors.Is(err, os.ErrNotExist) {
					next.Close()
					return nil, nil, ErrExportConflict
				}
			}
		}
		info := fi.Sys().(*syscall.Stat_t)
		chain = append(chain, exportDirID{info.Dev, info.Ino})
		dir = next
	}
	return dir, chain, nil
}

func (l *exportLayout) disjoint() bool {
	for i, path := range l.paths {
		for j, other := range l.paths {
			if i != j && (strings.HasPrefix(path+"/", other+"/") || slices.Contains(l.chains[i], l.chains[j][len(l.chains[j])-1])) {
				return false
			}
		}
	}
	return true
}

func openExport(dst string, roots [2]string) (*os.File, exportLayout, error) {
	if !ordinaryUser(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()) ||
		len(dst) > 4095 || !strings.HasPrefix(dst, "/tmp/") || filepath.Clean(dst) != dst || filepath.Base(dst) != exportName ||
		!exportParent.MatchString(filepath.Base(filepath.Dir(dst))) {
		return nil, exportLayout{}, ErrExportConflict
	}
	layout := exportLayout{paths: [3]string{filepath.Dir(dst), roots[0], roots[1]}}
	var parent *os.File
	for i, path := range layout.paths {
		dir, chain, err := exportDir(path, i == 0)
		if err != nil {
			if parent != nil {
				parent.Close()
			}
			return nil, exportLayout{}, err
		}
		layout.chains[i] = chain
		if i == 0 {
			parent = dir
		} else {
			dir.Close()
		}
	}
	if !layout.disjoint() {
		parent.Close()
		return nil, exportLayout{}, ErrExportConflict
	}
	return parent, layout, nil
}

// Never rely just on a display path or leaf inode: compare the complete
// chains again and reject every entry other than the single expected name.
func (l *exportLayout) unchanged(expected string) bool {
	for i, path := range l.paths {
		dir, chain, err := exportDir(path, i == 0)
		if err != nil {
			return false
		}
		ok := slices.Equal(chain, l.chains[i])
		if i == 0 && ok {
			names, err := dir.Readdirnames(2)
			ok = (err == nil || err == io.EOF) && ((expected == "" && len(names) == 0) ||
				(len(names) == 1 && names[0] == expected))
		}
		dir.Close()
		if !ok {
			return false
		}
	}
	return true
}
