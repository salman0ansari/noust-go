// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxEntries = 1024
	maxDepth   = 16
	maxFile    = 16 << 20
	maxTotal   = 64 << 20
	checkpoint = ".noust-checkpoint"
)

type artifact struct {
	SHA256     string `json:"sha256"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	IndexBytes int64  `json:"index_bytes"`
}

type scanner struct {
	artifact
	hash    hash.Hash
	entries int
	staged  bool
	capture *SiteTree
}

func scan(ctx context.Context, src, dst *os.File, staged bool) (artifact, error) {
	return scanTree(ctx, src, dst, staged, nil)
}

func scanTree(ctx context.Context, src, dst *os.File, staged bool, capture *SiteTree) (artifact, error) {
	if capture != nil && (!staged || dst != nil) {
		return artifact{}, ErrSelection
	}
	s := scanner{hash: sha256.New(), staged: staged, capture: capture}
	io.WriteString(s.hash, "noust-static-v1\x00")
	if err := s.tree(ctx, src, dst, "", 0); err != nil {
		return artifact{}, err
	}
	if s.IndexBytes == 0 {
		return artifact{}, errors.New("static release requires a nonempty index.html at its root")
	}
	s.SHA256 = hex.EncodeToString(s.hash.Sum(nil))
	return s.artifact, ctx.Err()
}

func (s *scanner) tree(ctx context.Context, src, dst *os.File, prefix string, depth int) error {
	if depth > maxDepth {
		return errors.New("static directory too deep")
	}
	limit := maxEntries - s.entries
	if s.staged && depth == 0 {
		limit++ // The private checkpoint is not artifact content.
	}
	list, err := names(src, limit)
	if err != nil {
		return err
	}
	if s.capture != nil && depth != 0 && len(list) == 0 {
		// The file-only archive writer cannot reconstruct an empty directory.
		return ErrSelection
	}
	sort.Strings(list)
	for _, name := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.staged && depth == 0 && name == checkpoint {
			continue
		}
		s.entries++
		if s.entries > maxEntries || !utf8.ValidString(name) || strings.HasPrefix(name, ".") ||
			strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, unicode.IsControl) != -1 {
			return errors.New("hidden, unsafe or too many artifact entries")
		}
		fi, err := os.Lstat(child(src, name))
		if err != nil {
			return err
		}
		if err := s.entry(ctx, src, dst, prefix, name, depth, fi.IsDir()); err != nil {
			return err
		}
	}
	if dst != nil {
		return dst.Sync()
	}
	return nil
}

func (s *scanner) entry(ctx context.Context, src, dst *os.File, prefix, name string, depth int, isDir bool) error {
	f, err := openChild(src, name, isDir, s.staged)
	if err != nil {
		return err
	}
	defer f.Close()
	path := prefix + name
	if isDir {
		fmt.Fprintf(s.hash, "D%s\x00", path)
		var sub *os.File
		if dst != nil {
			if err := os.Mkdir(child(dst, name), 0700); err != nil {
				return err
			}
			sub, err = openChild(dst, name, true, true)
			if err != nil {
				return err
			}
			defer sub.Close()
		}
		return s.tree(ctx, f, sub, path+"/", depth+1)
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()
	if size < 0 || size > maxFile || s.Bytes+size > maxTotal {
		return errors.New("static release exceeds per-file or total byte limit")
	}
	fmt.Fprintf(s.hash, "F%s\x00%d\x00", path, size)
	copyFile := func(to io.Writer) error {
		n, err := io.Copy(to, io.LimitReader(f, size+1))
		if err != nil {
			return err
		}
		if n != size {
			return errors.New("file changed while reading artifact")
		}
		return nil
	}
	s.Files++
	s.Bytes += size
	if path == "index.html" {
		s.IndexBytes = size
	}
	if s.capture != nil {
		// Hash and retain the same stream, never a second read by path.
		sink := s.capture.file(ctx, path, size)
		if err := copyFile(io.MultiWriter(s.hash, sink)); err != nil {
			return err
		}
		return sameSiteEntry(src, name, fi)
	}
	if dst == nil {
		return copyFile(s.hash)
	}
	return create(dst, name, func(out *os.File) error {
		return copyFile(io.MultiWriter(s.hash, out))
	})
}
