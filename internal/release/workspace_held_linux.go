// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"syscall"
)

// IndexAnchor is an opaque identity of one marked ordinary private root.
// It contains no open descriptor (in particular no copy of the flock owner).
type IndexAnchor struct {
	dev, inode   uint64
	uid          uint32
	markerDigest [sha256.Size]byte
}

func (IndexAnchor) String() string     { return "[private release identity]" }
func (a IndexAnchor) GoString() string { return a.String() }

const maxHeldIndex = 1 << 20

// WithHeldIndex checks the ordinary current selection and transfers one
// bounded, verified index to a trusted in-process commit callback while the
// release lock is still held. An empty anchor is for first capture only.
// Commit must only install a pointer and must never block, call back into the
// store, perform I/O or retain a body it rejects. Selection is never changed.
func (w PrivateWorkspace) WithHeldIndex(ctx context.Context, current, tree, index string, anchor IndexAnchor,
	commit func(IndexAnchor, Proof, []byte) bool) error {
	if ctx == nil || commit == nil || !ValidCheckPins(current, tree, index) {
		return ErrSelection
	}
	s, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if s.paired || current != s.Current {
		return ErrSelection
	}
	inode, err := s.root.Stat()
	if err != nil {
		return ErrWorkspace
	}
	st := inode.Sys().(*syscall.Stat_t)
	identity := IndexAnchor{dev: uint64(st.Dev), inode: uint64(st.Ino), uid: st.Uid, markerDigest: sha256.Sum256(s.key)}
	if anchor != (IndexAnchor{}) && anchor != identity {
		return ErrSelection
	}

	a, err := s.verify(ctx, current)
	if err != nil || a.SHA256 != tree || a.IndexBytes <= 0 || a.IndexBytes > maxHeldIndex {
		return ErrSelection
	}
	body, proof, err := s.indexGET(ctx, current, a)
	if err != nil || proof.Current != current || proof.SHA256 != tree || proof.IndexSHA256 != index ||
		int64(len(body)) != proof.IndexBytes {
		return ErrSelection
	}

	// Recheck the operator's spelling without copying or opening a new
	// lock-owning descriptor. The trusted local owner must not edit around
	// the manager's lock. Marker bytes never leave the lease.
	named, err := os.Lstat(w.Root)
	if err != nil || !os.SameFile(inode, named) || !safe(named, true) {
		return ErrSelection
	}
	mark, err := readSmall(s.root, marker)
	if err != nil || mark != hex.EncodeToString(s.key)+"\n" || ctx.Err() != nil {
		return ErrSelection
	}
	if !commit(identity, proof, body) {
		return ErrSelection
	}
	return nil
}
