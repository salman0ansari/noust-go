// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const protectedMarkerPrefix = "NRP3 identity-only "

type protectedRoot struct {
	dir *os.File
	key []byte
}

func (r *protectedRoot) close() {
	clear(r.key)
	_ = r.dir.Close()
}

func (w PrivateWorkspace) protectedParent(ctx context.Context) (*os.File, error) {
	if ctx == nil || w.check(ctx) != nil {
		return nil, ErrWorkspace
	}
	parent, err := protectedpath.OpenParent(w.Root)
	if err != nil {
		return nil, ErrWorkspace
	}
	return parent, nil
}

func (w PrivateWorkspace) openProtectedRoot(ctx context.Context, sealed bool) (*protectedRoot, error) {
	parent, err := w.protectedParent(ctx)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	dir, err := openChild(parent, filepath.Base(w.Root), true, true)
	if err != nil {
		return nil, ErrWorkspace
	}
	r := &protectedRoot{dir: dir}
	valid := false
	defer func() {
		if !valid {
			r.close()
		}
	}()
	info, err := dir.Stat()
	if err != nil || !safe(info, true) || syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrWorkspace
	}
	// The *name* still protects ancestors from the older released
	// binaries, but the *bytes* are never a valid old 65-byte root key.
	mark, err := readSmall(dir, pairedRootMarker)
	raw, prefix := strings.CutPrefix(mark, protectedMarkerPrefix)
	key, ended := strings.CutSuffix(raw, "\n")
	if err != nil || !prefix || !ended || !digestRE.MatchString(key) {
		return nil, ErrWorkspace
	}
	list, err := storeNames(dir, 4)
	count := 3
	if sealed {
		count++
	}
	if err != nil || len(list) != count {
		return nil, ErrWorkspace
	}
	for _, name := range list {
		switch name {
		case pairedRootMarker:
		case pairingName:
			if !sealed {
				return nil, ErrWorkspace
			}
		case "releases", "served":
			empty, err := openChild(dir, name, true, true)
			if err != nil {
				return nil, ErrWorkspace
			}
			entries, err := storeNames(empty, 0)
			empty.Close()
			if err != nil || len(entries) != 0 {
				return nil, ErrWorkspace
			}
		default:
			return nil, ErrWorkspace
		}
	}
	// A clean inventory has unique filesystem names and exactly the
	// expected cardinality, so both managed dirs and seal must be present.
	r.key, _ = hex.DecodeString(key)
	valid = true
	return r, nil
}

func (r *protectedRoot) digest(p Pair, role string) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) {
		return "", ErrWorkspace
	}
	fi, err := r.dir.Stat()
	if err != nil || !safe(fi, true) {
		return "", ErrWorkspace
	}
	st := fi.Sys().(*syscall.Stat_t)
	mac := hmac.New(sha256.New, r.key)
	fmt.Fprintf(mac, "noust/release-pair/v3/identity-only\x00%s\x00%d:%d:%d\x00%s\x00%s",
		role, st.Uid, st.Dev, st.Ino, p.Generation, p.Scope)
	if role == "binding" {
		if !digestRE.MatchString(p.Workspace) || !digestRE.MatchString(p.Ledger) {
			return "", ErrWorkspace
		}
		fmt.Fprintf(mac, "\x00%s\x00%s", p.Workspace, p.Ledger)
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (r *protectedRoot) seal(p Pair) (string, error) {
	w, err := r.digest(p, "workspace")
	if err != nil || w != p.Workspace {
		return "", ErrWorkspace
	}
	s, err := r.digest(p, "binding")
	if err != nil {
		return "", err
	}
	return "NRP3 identity-only " + p.Generation + " " + p.Scope + " " + p.Workspace + " " + p.Ledger + " " + s + "\n", nil
}

// SeedProtectedPair initializes an empty, non-adoptable identity-only root.
// It publishes an incompatible marker directly, not as an edit of a v2 root.
func (w PrivateWorkspace) SeedProtectedPair(ctx context.Context, p Pair) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) || p.Workspace != "" || p.Ledger != "" {
		return "", ErrWorkspace
	}
	parent, err := w.protectedParent(ctx)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := initRootAt(parent, filepath.Base(w.Root), pairedRootMarker, protectedMarkerPrefix); err != nil {
		return "", ErrWorkspace
	}
	r, err := w.openProtectedRoot(ctx, false)
	if err != nil {
		return "", err
	}
	defer r.close()
	return r.digest(p, "workspace")
}

func (w PrivateWorkspace) SealProtectedPair(ctx context.Context, p Pair) error {
	r, err := w.openProtectedRoot(ctx, false)
	if err != nil {
		return err
	}
	defer r.close()
	body, err := r.seal(p)
	if err != nil || ctx.Err() != nil || put(r.dir, pairingName, body) != nil || r.dir.Sync() != nil {
		return ErrWorkspace
	}
	return nil
}

// ValidateProtectedPair authenticates the exact empty peer, read-only. It
// never returns a PairLease and cannot plan, stage, recover or switch.
func (w PrivateWorkspace) ValidateProtectedPair(ctx context.Context, p Pair) error {
	r, err := w.openProtectedRoot(ctx, true)
	if err != nil {
		return err
	}
	defer r.close()
	body, err := r.seal(p)
	if err != nil {
		return err
	}
	f, err := openChild(r.dir, pairingName, false, true)
	if err != nil {
		return ErrWorkspace
	}
	defer f.Close()
	got, err := io.ReadAll(io.LimitReader(f, int64(len(body)+1)))
	if err != nil || !hmac.Equal(got, []byte(body)) || ctx.Err() != nil {
		return ErrWorkspace
	}
	return nil
}
