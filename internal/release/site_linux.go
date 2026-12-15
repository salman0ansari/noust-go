// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

// SiteBinding comes from a separately verified, locked static demo. The
// caller resolves the exact owner/app IDs, checks disjoint roots and binds
// the verified database bytes and selection identity. This package cannot
// infer ownership or authorization from these strings.
type SiteBinding struct {
	Domain, Team, Project, Environment string `json:"-"`
	InventorySHA256, InventoryIdentity string `json:"-"`
	Current, SHA256, IndexSHA256       string `json:"-"`
}

// SiteProof is a consistency tag for one review, not a session credential
// or publisher signature. The cooperating workspace owner holds its key.
type SiteProof struct {
	IndexBytes int64  `json:"index_bytes"`
	Seal       string `json:"seal"`
}

func (SiteProof) String() string     { return "[private site proof]" }
func (p SiteProof) GoString() string { return p.String() }

func (b SiteBinding) valid() bool {
	shape := appshape.Creation{Domain: b.Domain, Team: b.Team, Project: b.Project, Environment: b.Environment}
	return shape.Valid() &&
		digestRE.MatchString(b.InventorySHA256) && digestRE.MatchString(b.InventoryIdentity) &&
		ValidCheckPins(b.Current, b.SHA256, b.IndexSHA256)
}

// ReviewSite takes the existing nonblocking release lease second, after
// the caller's static lease. It opens only read-only descriptors, never
// calls the static store, starts a listener or changes the selection.
func (w PrivateWorkspace) ReviewSite(ctx context.Context, b SiteBinding) (SiteProof, error) {
	return w.siteProof(ctx, b, nil)
}

// VerifySite recomputes the proof for fresh, trusted inputs and compares
// under the same lease. It never returns a replacement for a stale proof.
func (w PrivateWorkspace) VerifySite(ctx context.Context, b SiteBinding, expected SiteProof) error {
	_, err := w.siteProof(ctx, b, &expected)
	return err
}

func (w PrivateWorkspace) siteProof(ctx context.Context, b SiteBinding, expected *SiteProof) (SiteProof, error) {
	if err := ctx.Err(); err != nil {
		return SiteProof{}, err
	}
	if !b.valid() || (expected != nil && (expected.IndexBytes < 1 || expected.IndexBytes > maxFile ||
		!digestRE.MatchString(expected.Seal))) {
		return SiteProof{}, ErrSelection
	}
	s, err := w.open(ctx)
	if err != nil {
		return SiteProof{}, err
	}
	defer s.close()
	if b.Current != s.Current {
		return SiteProof{}, ErrSelection
	}
	before, err := s.siteIdentity(w)
	if err != nil {
		return SiteProof{}, err
	}
	// readCurrent checks the served receipt, the complete checkpointed
	// tree and the actual index (including a second scan under the lease).
	body, p, err := s.readCurrent(ctx)
	clear(body)
	if ctx.Err() != nil {
		return SiteProof{}, ctx.Err()
	}
	if err != nil || p.Current != b.Current || p.SHA256 != b.SHA256 || p.IndexSHA256 != b.IndexSHA256 ||
		p.IndexBytes <= 0 || p.IndexBytes != int64(len(body)) {
		return SiteProof{}, ErrSelection
	}
	proof := SiteProof{IndexBytes: p.IndexBytes, Seal: s.siteSeal(w, b, before, p.IndexBytes)}
	after, err := s.siteIdentity(w)
	if err != nil || before != after {
		return SiteProof{}, ErrWorkspace
	}
	if expected != nil && (!hmac.Equal([]byte(expected.Seal), []byte(proof.Seal)) || expected.IndexBytes != proof.IndexBytes) {
		return SiteProof{}, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return SiteProof{}, err
	}
	return proof, nil
}

// Bind the named root to the descriptor holding the lease. Track the
// actual current symlink, not merely its target string. Replacing the link
// during a normal switch back to the same ID requires fresh review.
// Device/inode/ctime are observations, not a durable monotonic epoch:
// restoration of an identical filesystem snapshot is not detectable.
func (s *store) siteIdentity(w PrivateWorkspace) (string, error) {
	named, err := walk(w.Root, true)
	if err != nil {
		return "", ErrWorkspace
	}
	defer named.Close()
	root, err := named.Stat()
	if err != nil || !safe(root, true) {
		return "", ErrWorkspace
	}
	held, err := s.root.Stat()
	if err != nil || !os.SameFile(root, held) {
		return "", ErrWorkspace
	}
	link, err := os.Lstat(child(s.root, "current"))
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		return "", ErrWorkspace
	}
	if current, err := s.current(); err != nil || current != s.Current {
		return "", ErrWorkspace
	}
	r, l := root.Sys().(*syscall.Stat_t), link.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d/%d:%d:%d:%d",
		r.Dev, r.Ino, r.Ctim.Sec, r.Ctim.Nsec, l.Dev, l.Ino, l.Ctim.Sec, l.Ctim.Nsec), nil
}

func (s *store) siteSeal(w PrivateWorkspace, b SiteBinding, identity string, indexBytes int64) string {
	// The marker supplies the root-local MAC key. All fields are validated,
	// NUL-free and positionally framed. The domain differs from reviews of
	// an unpublished source, queue stages, checkpoints and served receipts.
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "noust/site-review/v1\x00%s\x00%s\x00", w.Root, identity)
	fmt.Fprintf(mac, "%s\x00%s\x00%s\x00%s\x00", b.Domain, b.Team, b.Project, b.Environment)
	fmt.Fprintf(mac, "%s\x00%s\x00", b.InventorySHA256, b.InventoryIdentity)
	fmt.Fprintf(mac, "%s\x00%s\x00%s\x00%d\x00%d\x00", b.Current, b.SHA256, b.IndexSHA256, indexBytes, len(s.Releases))
	// Include even never-selected stages. openStore checks each checkpoint
	// and successful receipt and reconstructs a deterministic newest-first list.
	for _, r := range s.Releases {
		fmt.Fprintf(mac, "%s\x00%s\x00%t\x00", r.ID, r.SHA256, r.Served)
	}
	return hex.EncodeToString(mac.Sum(nil))
}
