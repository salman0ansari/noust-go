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
	"path/filepath"
	"strings"
	"syscall"
)

const policyOnlyMarkerPrefix = "NRP3 policy-only "

func (w PrivateWorkspace) openPolicyOnlyRoot(ctx context.Context, sealed bool) (*protectedRoot, error) {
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
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrWorkspace
	}
	raw, err := readSmall(dir, pairedRootMarker)
	content, prefix := strings.CutPrefix(raw, policyOnlyMarkerPrefix)
	key, newline := strings.CutSuffix(content, "\n")
	if err != nil || !prefix || !newline || !digestRE.MatchString(key) {
		return nil, ErrWorkspace
	}
	n := 3
	if sealed {
		n++
	}
	entries, err := storeNames(dir, n)
	if err != nil || len(entries) != n {
		return nil, ErrWorkspace
	}
	for _, name := range entries {
		switch name {
		case pairedRootMarker:
		case pairingName:
			if !sealed {
				return nil, ErrWorkspace
			}
		case "releases", "served":
			d, err := openChild(dir, name, true, true)
			if err != nil {
				return nil, ErrWorkspace
			}
			contents, err := storeNames(d, 0)
			d.Close()
			if err != nil || len(contents) != 0 {
				return nil, ErrWorkspace
			}
		default:
			return nil, ErrWorkspace
		}
	}
	r.key, _ = hex.DecodeString(key)
	valid = true
	return r, nil
}

func (r *protectedRoot) policyOnlyDigest(p Pair, role string) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) {
		return "", ErrWorkspace
	}
	info, err := r.dir.Stat()
	if err != nil || !safe(info, true) {
		return "", ErrWorkspace
	}
	st := info.Sys().(*syscall.Stat_t)
	h := hmac.New(sha256.New, r.key)
	fmt.Fprintf(h, "noust/release-pair/v3/policy-only\x00%s\x00%d:%d:%d\x00%s\x00%s",
		role, st.Uid, st.Dev, st.Ino, p.Generation, p.Scope)
	if role == "binding" {
		if !digestRE.MatchString(p.Workspace) || !digestRE.MatchString(p.Ledger) {
			return "", ErrWorkspace
		}
		fmt.Fprintf(h, "\x00%s\x00%s", p.Workspace, p.Ledger)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *protectedRoot) policyOnlySeal(p Pair) (string, error) {
	workspace, err := r.policyOnlyDigest(p, "workspace")
	if err != nil || workspace != p.Workspace {
		return "", ErrWorkspace
	}
	seal, err := r.policyOnlyDigest(p, "binding")
	if err != nil {
		return "", err
	}
	return policyOnlyMarkerPrefix + p.Generation + " " + p.Scope + " " + p.Workspace + " " + p.Ledger + " " + seal + "\n", nil
}

// SeedProtectedPolicyPair creates an exact, empty policy-only peer. It does
// not initialize, upgrade or adopt either a regular or identity-only root.
func (w PrivateWorkspace) SeedProtectedPolicyPair(ctx context.Context, p Pair) (string, error) {
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) || p.Workspace != "" || p.Ledger != "" {
		return "", ErrWorkspace
	}
	parent, err := w.protectedParent(ctx)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := initRootAt(parent, filepath.Base(w.Root), pairedRootMarker, policyOnlyMarkerPrefix); err != nil {
		return "", ErrWorkspace
	}
	r, err := w.openPolicyOnlyRoot(ctx, false)
	if err != nil {
		return "", err
	}
	defer r.close()
	return r.policyOnlyDigest(p, "workspace")
}

func (w PrivateWorkspace) SealProtectedPolicyPair(ctx context.Context, p Pair) error {
	r, err := w.openPolicyOnlyRoot(ctx, false)
	if err != nil {
		return err
	}
	defer r.close()
	body, err := r.policyOnlySeal(p)
	if err != nil || ctx.Err() != nil || put(r.dir, pairingName, body) != nil || r.dir.Sync() != nil {
		return ErrWorkspace
	}
	return nil
}

// WithProtectedPolicyPair holds the verified empty peer for the internal
// ledger policy transaction. No release handle or operation is exposed.
func (w PrivateWorkspace) WithProtectedPolicyPair(ctx context.Context, p Pair, action func() error) error {
	if action == nil {
		return ErrWorkspace
	}
	r, err := w.openPolicyOnlyRoot(ctx, true)
	if err != nil {
		return err
	}
	defer r.close()
	body, err := r.policyOnlySeal(p)
	if err != nil {
		return err
	}
	f, err := openChild(r.dir, pairingName, false, true)
	if err != nil {
		return ErrWorkspace
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(len(body)+1)))
	closeErr := f.Close()
	if err != nil || closeErr != nil || !hmac.Equal(got, []byte(body)) || ctx.Err() != nil {
		return ErrWorkspace
	}
	return action()
}
