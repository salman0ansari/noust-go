// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"syscall"
)

// SiteTree holds one detached, verified point-in-time snapshot. The only
// paths are regular files relative to the selected release, in tree digest
// order. Zero-length files are included; empty directories are rejected
// because the file-only writer would silently drop them. No receipt, root,
// open handle or marker key escapes.
type SiteTree struct {
	Files []SiteFile `json:"-"`
}

// SiteFile contains private, untrusted static bytes. Do not log or render.
type SiteFile struct {
	Name string `json:"-"`
	Data []byte `json:"-"`
}

func (SiteTree) String() string     { return "[private site tree]" }
func (t SiteTree) GoString() string { return t.String() }
func (SiteFile) String() string     { return "[private site file]" }
func (f SiteFile) GoString() string { return f.String() }

// Clear releases references and wipes the owned payload buffers. Call when
// all synchronous readers are finished. It cannot erase independent copies.
func (t *SiteTree) Clear() {
	if t == nil {
		return
	}
	for i := range t.Files {
		clear(t.Files[i].Data)
	}
	clear(t.Files)
	t.Files = nil
}

// The scanner has already enforced the total, per-file and entry limits.
// A fixed-length destination cannot grow even on a concurrent append; the
// scanner also requires the exact count followed by EOF (including empty files).
type siteBuffer struct {
	ctx       context.Context
	remaining []byte
}

func (t *SiteTree) file(ctx context.Context, name string, size int64) *siteBuffer {
	data := make([]byte, size)
	t.Files = append(t.Files, SiteFile{Name: name, Data: data})
	return &siteBuffer{ctx: ctx, remaining: data}
}

func (b *siteBuffer) Write(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > len(b.remaining) {
		return 0, ErrSelection
	}
	n := copy(b.remaining, p)
	b.remaining = b.remaining[n:]
	return n, nil
}

func sameSiteEntry(dir *os.File, name string, before os.FileInfo) error {
	after, err := os.Lstat(child(dir, name))
	if err != nil || !safe(after, true) || !os.SameFile(before, after) ||
		before.Size() != after.Size() || before.Sys().(*syscall.Stat_t).Ctim != after.Sys().(*syscall.Stat_t).Ctim {
		return ErrSelection
	}
	return nil
}

// ReadSiteTree captures a reviewed selection while holding the ordinary
// nonblocking release lease, second after the caller's static owner lease.
// The caller must first check the owner and disjoint roots and must publish
// only after both checks return successfully. No archive writer runs under
// this lock. The selection may change after capture. Call Clear on success,
// including when a later owner check or archive operation fails.
func (w PrivateWorkspace) ReadSiteTree(ctx context.Context, b SiteBinding, expected SiteProof) (SiteTree, error) {
	if err := ctx.Err(); err != nil {
		return SiteTree{}, err
	}
	if !b.valid() || expected.IndexBytes < 1 || expected.IndexBytes > maxFile || !digestRE.MatchString(expected.Seal) {
		return SiteTree{}, ErrSelection
	}
	s, err := w.open(ctx)
	if err != nil {
		return SiteTree{}, err
	}
	defer s.close()
	var tree SiteTree
	err = s.readSiteTree(ctx, w, b, expected, &tree)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		tree.Clear()
		return SiteTree{}, err
	}
	return tree, nil
}

func (s *store) readSiteTree(ctx context.Context, w PrivateWorkspace, b SiteBinding, expected SiteProof, tree *SiteTree) error {
	selected := s.lookup(s.Current)
	if s.Current != b.Current || !selected.Served || selected.SHA256 != b.SHA256 {
		return ErrSelection
	}
	identity, err := s.siteIdentity(w)
	if err != nil {
		return err
	}
	seal := s.siteSeal(w, b, identity, expected.IndexBytes)
	if !hmac.Equal([]byte(expected.Seal), []byte(seal)) {
		return ErrSelection
	}
	dir, err := openChild(s.releases, s.Current, true, true)
	if err != nil {
		return ErrWorkspace
	}
	defer dir.Close()
	before, err := dir.Stat()
	if err != nil {
		return ErrWorkspace
	}

	captured, err := scanTree(ctx, dir, nil, true, tree)
	if err != nil || captured.SHA256 != b.SHA256 || captured.IndexBytes != expected.IndexBytes ||
		captured.Files != len(tree.Files) || tree.indexSHA256() != b.IndexSHA256 {
		return ErrSelection
	}

	// Independently rescan the selected private tree and verify its
	// checkpoint and served receipt. A switch, replacement or failed scan
	// invalidates the whole capture, never just one member.
	after, err := s.verify(ctx, s.Current)
	if err != nil || after != captured || sameSiteEntry(s.releases, s.Current, before) != nil {
		return ErrSelection
	}
	current, err := s.siteIdentity(w)
	if err != nil || current != identity || ctx.Err() != nil {
		return ErrWorkspace
	}
	return nil
}

func (t SiteTree) indexSHA256() string {
	for _, f := range t.Files {
		if f.Name == "index.html" {
			sum := sha256.Sum256(f.Data)
			return hex.EncodeToString(sum[:])
		}
	}
	return ""
}
