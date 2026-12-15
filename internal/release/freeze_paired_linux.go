// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// The name fences legacy initializers; the payload is incompatible with
// v2, identity-only and policy-only stores. There is no in-place conversion.
const freezeMarkerPrefix = "NRP4 freeze-paired "

type freezeIdentity struct {
	workspace PrivateWorkspace
	marker    [sha256.Size]byte
	binding   string // empty only during initialization, before a lease escapes
}

func sameFreezeDir(parent *os.File, name string, held *os.File) bool {
	named, err := os.Lstat(child(parent, name))
	if err != nil || !named.IsDir() || !safe(named, true) {
		return false
	}
	pinned, err := held.Stat()
	return err == nil && os.SameFile(named, pinned)
}

// Revalidate the named peer as well as the held descriptors. A long-lived
// coordinator must not keep working on a renamed or replaced fixture.
func (s *store) freezeMatches() bool {
	id := s.freeze
	parent, err := id.workspace.protectedParent(context.Background())
	if err != nil {
		return false
	}
	defer parent.Close()
	if !sameFreezeDir(parent, filepath.Base(id.workspace.Root), s.root) ||
		!sameFreezeDir(s.root, "releases", s.releases) || !sameFreezeDir(s.root, "served", s.served) {
		return false
	}
	raw, err := readSmall(s.root, pairedRootMarker)
	if err != nil || sha256.Sum256([]byte(raw)) != id.marker {
		return false
	}
	got, exists, err := s.switchFile(pairingName)
	return err == nil && exists == (id.binding != "") && hmac.Equal([]byte(got), []byte(id.binding))
}

func (w PrivateWorkspace) openFreezeStore(ctx context.Context, p Pair) (*store, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) {
		return nil, ErrWorkspace
	}
	parent, err := w.protectedParent(ctx)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	root, err := openChild(parent, filepath.Base(w.Root), true, true)
	if err != nil {
		return nil, ErrWorkspace
	}
	s, err := openStoreRoot(root, true, freezeMarkerPrefix)
	if err != nil {
		return nil, ErrWorkspace
	}
	fi, err := root.Stat()
	if err != nil || ctx.Err() != nil {
		s.close()
		return nil, ErrWorkspace
	}
	// Derive a distinct key for all existing artifact, review and journal
	// seals, not just for the pair record. No release key is user-supplied.
	st := fi.Sys().(*syscall.Stat_t)
	s.freeze = &freezeIdentity{
		workspace: w,
		marker:    sha256.Sum256([]byte(freezeMarkerPrefix + hex.EncodeToString(s.key) + "\n")),
	}
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "noust/static-freeze/key/v4\x00%s\x00%d:%d:%d\x00%s\x00%s",
		w.Root, st.Uid, st.Dev, st.Ino, p.Generation, p.Scope)
	clear(s.key)
	s.key = mac.Sum(nil)
	return s, nil
}

// SeedFreezePair creates a fresh private fixture below an unmanaged parent.
// The coordinator preflights both siblings before calling this initializer.
func (w PrivateWorkspace) SeedFreezePair(ctx context.Context, p Pair) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) ||
		p.Workspace != "" || p.Ledger != "" {
		return "", ErrWorkspace
	}
	parent, err := w.protectedParent(ctx)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if ctx.Err() != nil || initRootAt(parent, filepath.Base(w.Root), pairedRootMarker, freezeMarkerPrefix) != nil {
		return "", ErrWorkspace
	}
	s, err := w.openFreezeStore(ctx, p)
	if err != nil {
		return "", err
	}
	defer s.close()
	if s.load(false) != nil || len(s.Releases) != 0 || s.Current != "" {
		return "", ErrWorkspace
	}
	return s.pairDigest(p, "workspace")
}

// SealFreezePair binds exactly the fresh workspace and the matching ledger.
// The marker alone is never sufficient for an operational lease.
func (w PrivateWorkspace) SealFreezePair(ctx context.Context, p Pair) error {
	s, err := w.openFreezeStore(ctx, p)
	if err != nil {
		return err
	}
	defer s.close()
	binding, err := s.pairRecord(p)
	if err != nil || s.load(false) != nil || len(s.Releases) != 0 || s.Current != "" ||
		ctx.Err() != nil || put(s.root, pairingName, binding) != nil || s.root.Sync() != nil {
		return ErrWorkspace
	}
	s.freeze.binding = binding
	if !s.freezeMatches() {
		return ErrWorkspace
	}
	return nil
}

// OpenFreezePair is for the trusted coordinator holding the exact NJQ4
// ledger. Only explicit reconciliation may open with a pending journal. The
// coordinator, not this filesystem lease, owns the transaction policy gate.
func (w PrivateWorkspace) OpenFreezePair(ctx context.Context, p Pair, pending bool) (*PairLease, error) {
	s, err := w.openFreezeStore(ctx, p)
	if err != nil {
		return nil, err
	}
	s.freeze.binding, err = s.pairRecord(p)
	if err != nil || s.load(pending) != nil || ctx.Err() != nil {
		s.close()
		return nil, ErrWorkspace
	}
	return &PairLease{w, s}, nil
}

// VerifyFreezePair checks immutable lease metadata only. It may be used by
// policy operations without reading a tentative "current" or settling a job.
// The coordinator must exclude Close for the duration of this call.
func (l *PairLease) VerifyFreezePair(ctx context.Context) error {
	if ctx == nil || ctx.Err() != nil || l == nil || l.s == nil || l.s.freeze == nil ||
		l.s.freeze.binding == "" || !l.s.freezeMatches() {
		return ErrWorkspace
	}
	return ctx.Err()
}
