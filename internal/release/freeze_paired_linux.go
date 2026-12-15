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

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

// The name fences legacy initializers; the payload is incompatible with
// v2, identity-only and policy-only stores. There is no in-place conversion.
const (
	freezeMarkerPrefix = "NRP4 freeze-paired "
	timedMarkerPrefix  = "NRP5 timed-paired "
)

// The trusted opener names a profile before it reads disk. Profiles cannot
// interpret each other's markers, pair records, receipts or switch frames.
type protectedPairProfile string

const (
	freezePairProfile protectedPairProfile = freezeMarkerPrefix
	timedPairProfile  protectedPairProfile = timedMarkerPrefix
)

func (p protectedPairProfile) namespaces() (key, digest string) {
	if p == timedPairProfile {
		return "noust/static-timed/key/v5", "noust/release-pair/v5/timed"
	}
	return "noust/static-freeze/key/v4", "noust/release-pair/v4/freeze"
}

type protectedPairIdentity struct {
	profile   protectedPairProfile
	workspace PrivateWorkspace
	parent    protectedpath.ParentPin
	marker    [sha256.Size]byte
	binding   string // empty only during initialization, before a lease escapes
}

func samePairedDir(parent *os.File, name string, held *os.File) bool {
	named, err := os.Lstat(child(parent, name))
	if err != nil || !named.IsDir() || !safe(named, true) {
		return false
	}
	pinned, err := held.Stat()
	return err == nil && os.SameFile(named, pinned)
}

// Revalidate the named peer as well as the held descriptors. A long-lived
// coordinator must not keep working on a renamed or replaced fixture.
func (s *store) protectedPairMatches() bool {
	id := s.protected
	parent, err := id.workspace.pairParent(context.Background(), id.parent)
	if err != nil {
		return false
	}
	defer parent.Close()
	if !samePairedDir(parent, filepath.Base(id.workspace.Root), s.root) ||
		!samePairedDir(s.root, "releases", s.releases) || !samePairedDir(s.root, "served", s.served) {
		return false
	}
	raw, err := readSmall(s.root, pairedRootMarker)
	if err != nil || sha256.Sum256([]byte(raw)) != id.marker {
		return false
	}
	got, exists, err := s.switchFile(pairingName)
	return err == nil && exists == (id.binding != "") && hmac.Equal([]byte(got), []byte(id.binding))
}

func (w PrivateWorkspace) pairParent(ctx context.Context, pin protectedpath.ParentPin) (*os.File, error) {
	if ctx == nil || w.check(ctx) != nil {
		return nil, ErrWorkspace
	}
	parent, err := protectedpath.OpenPinnedParent(w.Root, pin)
	if err != nil {
		return nil, ErrWorkspace
	}
	return parent, nil
}

func (w PrivateWorkspace) openProtectedPairStore(ctx context.Context, p Pair, profile protectedPairProfile, pin protectedpath.ParentPin) (*store, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) {
		return nil, ErrWorkspace
	}
	parent, err := w.pairParent(ctx, pin)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	root, err := openChild(parent, filepath.Base(w.Root), true, true)
	if err != nil {
		return nil, ErrWorkspace
	}
	s, err := openStoreRoot(root, true, string(profile))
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
	s.protected = &protectedPairIdentity{
		profile:   profile,
		workspace: w,
		parent:    pin,
		marker:    sha256.Sum256([]byte(string(profile) + hex.EncodeToString(s.key) + "\n")),
	}
	mac := hmac.New(sha256.New, s.key)
	keyNS, _ := profile.namespaces()
	fmt.Fprintf(mac, "%s\x00%s\x00%d:%d:%d\x00%s\x00%s",
		keyNS, w.Root, st.Uid, st.Dev, st.Ino, p.Generation, p.Scope)
	clear(s.key)
	s.key = mac.Sum(nil)
	return s, nil
}

// SeedFreezePair creates a fresh private fixture below an unmanaged parent.
// The coordinator preflights both siblings before calling this initializer.
func (w PrivateWorkspace) SeedFreezePair(ctx context.Context, p Pair) (string, error) {
	return w.seedProtectedPair(ctx, p, freezePairProfile, protectedpath.ParentPin{})
}

func (w PrivateWorkspace) seedProtectedPair(ctx context.Context, p Pair, profile protectedPairProfile, pin protectedpath.ParentPin) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) ||
		p.Workspace != "" || p.Ledger != "" {
		return "", ErrWorkspace
	}
	parent, err := w.pairParent(ctx, pin)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if ctx.Err() != nil || initRootAt(parent, filepath.Base(w.Root), pairedRootMarker, string(profile)) != nil {
		return "", ErrWorkspace
	}
	s, err := w.openProtectedPairStore(ctx, p, profile, pin)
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
	return w.sealProtectedPair(ctx, p, freezePairProfile, protectedpath.ParentPin{})
}

func (w PrivateWorkspace) sealProtectedPair(ctx context.Context, p Pair, profile protectedPairProfile, pin protectedpath.ParentPin) error {
	s, err := w.openProtectedPairStore(ctx, p, profile, pin)
	if err != nil {
		return err
	}
	defer s.close()
	binding, err := s.pairRecord(p)
	if err != nil || s.load(false) != nil || len(s.Releases) != 0 || s.Current != "" ||
		ctx.Err() != nil || put(s.root, pairingName, binding) != nil || s.root.Sync() != nil {
		return ErrWorkspace
	}
	s.protected.binding = binding
	if !s.protectedPairMatches() {
		return ErrWorkspace
	}
	return nil
}

// OpenFreezePair is for the trusted coordinator holding the exact NJQ4
// ledger. Only explicit reconciliation may open with a pending journal. The
// coordinator, not this filesystem lease, owns the transaction policy gate.
func (w PrivateWorkspace) OpenFreezePair(ctx context.Context, p Pair, pending bool) (*PairLease, error) {
	return w.openProtectedPair(ctx, p, freezePairProfile, pending, protectedpath.ParentPin{})
}

func (w PrivateWorkspace) openProtectedPair(ctx context.Context, p Pair, profile protectedPairProfile, pending bool, pin protectedpath.ParentPin) (*PairLease, error) {
	s, err := w.openProtectedPairStore(ctx, p, profile, pin)
	if err != nil {
		return nil, err
	}
	s.protected.binding, err = s.pairRecord(p)
	if err != nil || s.load(pending) != nil || ctx.Err() != nil {
		s.close()
		return nil, ErrWorkspace
	}
	return &PairLease{w: w, s: s, reconcileOnly: profile == timedPairProfile && pending}, nil
}

// VerifyFreezePair checks immutable lease metadata only. It may be used by
// policy operations without reading a tentative "current" or settling a job.
// The coordinator must exclude Close for the duration of this call.
func (l *PairLease) VerifyFreezePair(ctx context.Context) error {
	return l.verifyProtectedPair(ctx, freezePairProfile)
}

func (l *PairLease) verifyProtectedPair(ctx context.Context, profile protectedPairProfile) error {
	if ctx == nil || ctx.Err() != nil || l == nil || l.s == nil || l.s.protected == nil ||
		l.s.protected.profile != profile || l.s.protected.binding == "" || !l.s.protectedPairMatches() {
		return ErrWorkspace
	}
	return ctx.Err()
}
