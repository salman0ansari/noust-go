// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

// WithStaticOwner runs a single trusted, in-process release check while
// retaining the nonblocking snapshot lock. The release lock must be acquired
// second. The callback receives only an opaque selection identity, never a
// database, path or grant. Do not emit a receipt unless this method succeeds.
func (p DemoPin) WithStaticOwner(ctx context.Context, want StaticIdentity, releaseRoot string, check func(identity string) error) error {
	if !p.Valid() || !appshape.Creation(want).Valid() || !pathArgument(releaseRoot) || check == nil {
		return errDemo
	}
	if p.Root == releaseRoot || strings.HasPrefix(p.Root, releaseRoot+"/") || strings.HasPrefix(releaseRoot, p.Root+"/") {
		return errPath
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := locked(p.Root)
	if err != nil {
		return err
	}
	defer dir.Close()

	// Both roots remain independent. Pin the named directories and active
	// generation on each side of the release check, not just its input SHA.
	before, err := p.siteStamp(dir, releaseRoot)
	if err != nil {
		return err
	}
	validate := func() error {
		graph, err := p.graphLocked(ctx, staticDemoMark)
		if err != nil {
			return err
		}
		if !slices.Contains(graph.Applications, want) {
			return errDemo
		}
		after, err := p.siteStamp(dir, releaseRoot)
		if err != nil || before != after {
			return errPin
		}
		return ctx.Err()
	}
	if err = validate(); err != nil {
		return err
	}
	if err = check(before.generation); err != nil {
		return err
	}
	return validate()
}

type siteStamp struct {
	generation string
	peer       string
}

// Disallow aliases and ancestor relationships by device and inode as well
// as spelling. All path components have already passed privateDir.
func disjoint(path string, root os.FileInfo) bool {
	for ; path != "/"; path = filepath.Dir(path) {
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || os.SameFile(fi, root) {
			return false
		}
	}
	return true
}

func observed(fi os.FileInfo) string {
	s := info(fi)
	return fmt.Sprintf("%x:%x:%x:%x", s.Dev, s.Ino, s.Ctim.Sec, s.Ctim.Nsec)
}

func (p DemoPin) siteStamp(dir *os.File, other string) (siteStamp, error) {
	id, err := binding(p.Root)
	if err != nil || privateDir(other, false) != nil {
		return siteStamp{}, errPath
	}
	held, err := dir.Stat()
	if err != nil {
		return siteStamp{}, errPath
	}
	named, err := os.Lstat(p.Root)
	if err != nil || !os.SameFile(held, named) {
		return siteStamp{}, errPath
	}
	peer, err := os.Lstat(other)
	if err != nil || !peer.IsDir() || !disjoint(p.Root, peer) || !disjoint(other, held) {
		return siteStamp{}, errPath
	}
	// A normal rollback publishes a different active file even when it
	// restores identical bytes. Require a fresh review after that switch.
	// This is not a monotonic counter or a defense against a malicious UID.
	active, err := privateFile(filepath.Join(p.Root, "state", "noust.db"), 0400)
	if err != nil {
		return siteStamp{}, err
	}
	mark, err := privateFile(filepath.Join(p.Root, marker), 0400)
	if err != nil {
		return siteStamp{}, err
	}
	h := sha256.New()
	fmt.Fprintf(h, "noust/static-selection/v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		p.Root, id, p.SHA256, observed(held), observed(active), observed(mark))
	return siteStamp{generation: hex.EncodeToString(h.Sum(nil)), peer: observed(peer)}, nil
}
