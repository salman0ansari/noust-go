// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type result struct {
	Operation string `json:"operation"`
	ID        string `json:"id"`
	Current   string `json:"current"`
	Previous  string `json:"previous,omitempty"`
	Changed   bool   `json:"changed"`
	artifact
}

func execute(ctx context.Context, q request) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validPath(q.root) || (q.source != "" && (!validPath(q.source) || overlap(q.root, q.source))) {
		return nil, errors.New("use clean, absolute, non-overlapping paths")
	}
	if q.op == "init" {
		return struct {
			Initialized bool `json:"initialized"`
		}{true}, initRoot(q.root)
	}
	s, err := openStore(q.root)
	if err != nil {
		return nil, err
	}
	defer s.close()
	switch q.op {
	case "status":
		return s.inventory, nil
	case "plan", "stage":
		return s.prepare(ctx, q)
	case "verify":
		a, err := s.verify(ctx, q.id)
		return result{Operation: q.op, ID: q.id, Current: s.Current, artifact: a}, err
	case "activate", "rollback":
		return s.switchRelease(ctx, q, staticGate)
	}
	return nil, errors.New("unsupported release operation")
}

func (s *store) prepare(ctx context.Context, q request) (result, error) {
	src, err := walk(q.source, false)
	if err != nil {
		return result{}, err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil || !safe(fi, false) {
		return result{}, errUnsafe
	}
	id, err := s.nextID(time.Now(), q.commit)
	if err != nil {
		return result{}, err
	}
	res := result{Operation: q.op, ID: id, Current: s.Current}
	if q.op == "plan" {
		res.artifact, err = scan(ctx, src, nil, false)
		return res, err
	}
	tmp, err := os.MkdirTemp(child(s.root, "."), ".stage-")
	if err != nil {
		return result{}, err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(tmp) // Only our unpublished scratch tree.
		}
	}()
	dir, err := openChild(s.root, filepath.Base(tmp), true, true)
	if err != nil {
		return result{}, err
	}
	defer dir.Close()
	a, err := scan(ctx, src, dir, false)
	if err != nil {
		return result{}, err
	}
	if a.SHA256 != q.digest {
		return result{}, errors.New("source differs from pinned sha256; run plan again and review the change")
	}
	if err := put(dir, checkpoint, s.seal("staged", id, a.SHA256)); err != nil {
		return result{}, err
	}
	if err := dir.Sync(); err != nil {
		return result{}, err
	}
	// Read back from the private copy, not from the source.
	readback, err := scan(ctx, dir, nil, true)
	if err != nil || readback != a {
		return result{}, errors.New("staged artifact failed verification")
	}
	dest := child(s.releases, id)
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return result{}, errors.New("release name already in use")
	}
	if err := ctx.Err(); err != nil {
		return result{}, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return result{}, err
	}
	published = true
	if err := s.releases.Sync(); err != nil {
		return result{}, errors.New("release published but sync failed; inspect status")
	}
	res.Changed = true
	res.artifact = a
	return res, nil
}

// Gates only receive verified static metadata. No command, process, URL,
// path or handler can be supplied by the fixture or the CLI.
type healthGate func(context.Context, string, artifact) error

func staticGate(ctx context.Context, _ string, a artifact) error {
	if a.IndexBytes <= 0 {
		return errors.New("static index is empty")
	}
	return ctx.Err()
}

func (s *store) target(q request) (record, error) {
	if q.op == "rollback" {
		if s.Current == "" {
			return record{}, errors.New("no active release to roll back")
		}
		if q.id == "" {
			for _, r := range s.Releases {
				if r.Served && older(r.ID, s.Current) {
					return r, nil
				}
			}
			return record{}, errors.New("no older previously active release")
		}
	}
	r := s.lookup(q.id)
	if r.ID == "" || (q.op == "rollback" && !r.Served) {
		return record{}, errors.New("unknown release or never active; rollback requires a successful activation")
	}
	return r, nil
}

func (s *store) switchRelease(ctx context.Context, q request, gate healthGate) (result, error) {
	r, err := s.target(q)
	if err != nil {
		return result{}, err
	}
	a, err := s.verify(ctx, r.ID)
	if err != nil {
		return result{}, err
	}
	res := result{Operation: q.op, ID: r.ID, Current: r.ID, Previous: s.Current, artifact: a}
	if r.ID == s.Current {
		return res, nil
	}
	if s.Current != "" {
		if _, err := s.verify(ctx, s.Current); err != nil {
			return result{}, fmt.Errorf("cannot guarantee a verified fallback: %w", err)
		}
	}
	// Prepare the way back before changing current. Both renames are on
	// the same filesystem. No live link is removed before replacement.
	tmp, err := os.MkdirTemp(child(s.root, "."), ".switch-")
	if err != nil {
		return result{}, err
	}
	defer os.RemoveAll(tmp)
	previous, next := filepath.Join(tmp, "previous"), filepath.Join(tmp, "next")
	current := child(s.root, "current")
	if s.Current != "" {
		if err := os.Symlink("releases/"+s.Current, previous); err != nil {
			return result{}, err
		}
	}
	if err := os.Symlink("releases/"+r.ID, next); err != nil {
		return result{}, err
	}
	if err := ctx.Err(); err != nil {
		return result{}, err
	}
	if id, err := s.current(); err != nil || id != s.Current {
		return result{}, errors.New("current changed before activation")
	}
	if err := os.Rename(next, current); err != nil {
		return result{}, err
	}
	if err := s.confirm(ctx, r, gate); err != nil {
		// Restore even on cancellation. Never replace an unexpected link.
		if id, linkErr := s.current(); linkErr != nil || id != r.ID {
			return result{}, fmt.Errorf("%w; current changed, cannot restore safely", err)
		}
		var restoreErr error
		if s.Current == "" {
			restoreErr = os.Remove(current)
		} else {
			restoreErr = os.Rename(previous, current)
		}
		if restoreErr == nil {
			restoreErr = s.root.Sync()
		}
		if restoreErr != nil {
			return result{}, fmt.Errorf("%w; restore failed: %v; inspect status", err, restoreErr)
		}
		return result{}, fmt.Errorf("%w; original selection restored", err)
	}
	res.Changed = true
	return res, nil
}

func (s *store) confirm(ctx context.Context, r record, gate healthGate) error {
	if id, err := s.current(); err != nil || id != r.ID {
		return errors.New("switched link failed verification")
	}
	a, err := s.verify(ctx, r.ID)
	if err != nil {
		return err
	}
	if err := gate(ctx, r.ID, a); err != nil {
		return fmt.Errorf("static health gate failed: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.root.Sync(); err != nil {
		return err
	}
	if !r.Served {
		if err := put(s.served, r.ID, s.seal("served", r.ID, r.SHA256)); err != nil {
			return err
		}
		if err := s.served.Sync(); err != nil {
			return errors.Join(err, os.Remove(child(s.served, r.ID)))
		}
	}
	return nil
}
