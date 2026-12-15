// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// One owner and one nonblocking directory lock. Each revision is a closed
// SQLite file. Its separately allocated backup and the working file must be
// byte-identical before it is eligible to be the next editing base.
type workspace struct {
	demo                                               *demoLineage
	root, working, backups, identity, original, active string
	files                                              map[string]string
	size                                               int64
}

func newWorkspace(root string) *workspace {
	return &workspace{root: root, working: filepath.Join(root, "state", "noust.db"), backups: filepath.Join(root, "backups"), files: map[string]string{}}
}

func (w *workspace) backupName(sha string, fi os.FileInfo) string {
	st := info(fi)
	dir := strings.SplitN(w.identity, "/", 2)[0]
	return fmt.Sprintf("%s.%s.%x-%x.db", sha, dir, st.Dev, st.Ino)
}

func (w *workspace) read(ctx context.Context) error {
	return w.readFor(ctx, "")
}

// A demo-only reader must reject imports from the marker, before examining
// their database bytes. An empty requirement is reserved for ordinary
// workspace operations that accept all three verified formats.
func (w *workspace) readFor(ctx context.Context, requiredProfile string) error {
	if !only(w.root, marker, "backups", "state") {
		return errPath
	}
	var err error
	w.identity, err = binding(w.root)
	if err != nil {
		return err
	}
	if !only(filepath.Dir(w.working), "noust.db") {
		return errPath
	}
	var m strings.Builder
	path := filepath.Join(w.root, marker)
	if fi, e := privateFile(path, 0400); e != nil || fi.Size() > 512 {
		return errPath
	}
	if _, e := stream(ctx, path, 0400, &m); e != nil {
		return e
	}
	prefix := w.identity + "\n"
	profile := ""
	switch {
	case strings.HasPrefix(m.String(), prefix+staticDemoMark):
		profile = staticDemoMark
	case strings.HasPrefix(m.String(), prefix+demoMark):
		profile = demoMark
	}
	if requiredProfile != "" && profile != requiredProfile {
		return errDemo
	}
	if profile != "" {
		prefix += profile
		w.demo, err = demoForProfile(ctx, w.identity, profile == staticDemoMark)
		if err != nil {
			return err
		}
	}
	w.original = strings.TrimSuffix(strings.TrimPrefix(m.String(), prefix), "\n")
	if !digest(w.original) || m.String() != prefix+w.original+"\n" || (w.demo != nil && w.original != w.demo.digest) {
		return errPath
	}
	names, err := entries(w.backups, maxBackups)
	if err != nil || len(names) == 0 {
		return errPath
	}
	for _, name := range names {
		file := filepath.Join(w.backups, name)
		fi, e := privateFile(file, 0400)
		if e != nil {
			return e
		}
		sha, _, _ := strings.Cut(name, ".")
		if !digest(sha) || name != w.backupName(sha, fi) || w.files[sha] != "" {
			return errPath
		}
		w.size += fi.Size()
		if w.size > maxTotal {
			return errQuota
		}
		got, e := stream(ctx, file, 0400, io.Discard)
		if e != nil {
			return e
		}
		if got != sha {
			return errPin
		}
		if w.demo != nil {
			if err = w.demo.verify(ctx, file, sha); err != nil {
				return err
			}
		}
		w.files[sha] = file
	}
	w.active, err = stream(ctx, w.working, 0400, io.Discard)
	if err != nil {
		return err
	}
	if w.files[w.original] == "" || w.files[w.active] == "" {
		return errPin
	}
	if w.demo != nil && !w.demo.validHistory() {
		return errDemo
	}
	return validate(ctx, w.working, w.demo)
}

func (w *workspace) remember(ctx context.Context, candidate, sha string) error {
	if w.files[sha] != "" {
		return nil
	}
	fi, err := privateFile(candidate, 0400)
	if err != nil {
		return err
	}
	if len(w.files) >= maxBackups || w.size+fi.Size() > maxTotal {
		return errQuota
	}
	temp := filepath.Join(filepath.Dir(candidate), "backup")
	if err = copyPinned(ctx, candidate, temp, sha, 0400); err != nil {
		return err
	}
	defer os.Remove(temp)
	if err = seal(temp); err != nil {
		return err
	}
	fi, err = privateFile(temp, 0400)
	if err != nil {
		return err
	}
	dest := filepath.Join(w.backups, w.backupName(sha, fi))
	if _, err = os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return errPath
	}
	if os.Rename(temp, dest) != nil {
		return errPublish
	}
	w.files[sha] = dest
	actual, err := stream(ctx, dest, 0400, io.Discard)
	if err != nil || actual != sha || syncDir(w.backups) != nil {
		return errPublish
	}
	return nil
}

// Owner-read-only is an accidental-write guard, not a security boundary
// against the owner. Sync changes to the SQLite header and permissions too.
func seal(path string) error {
	if _, err := privateFile(path, 0600); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return errPublish
	}
	defer f.Close()
	if f.Chmod(0400) != nil || f.Sync() != nil {
		return errPublish
	}
	return nil
}

func (w *workspace) initRoot(ctx context.Context, pin string, demo, static bool) error {
	if os.Mkdir(filepath.Dir(w.working), 0700) != nil || os.Mkdir(w.backups, 0700) != nil {
		return errPublish
	}
	var err error
	w.identity, err = binding(w.root)
	if err != nil {
		return err
	}
	prefix := w.identity + "\n"
	if demo {
		w.demo, err = demoForProfile(ctx, w.identity, static)
		if err != nil {
			return err
		}
		pin = w.demo.digest
		if static {
			prefix += staticDemoMark
		} else {
			prefix += demoMark
		}
	}
	w.original = pin
	path := filepath.Join(w.root, marker)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errPublish
	}
	_, err = io.WriteString(f, prefix+pin+"\n")
	if f.Close() != nil || err != nil || seal(path) != nil || syncDir(w.root) != nil || syncDir(filepath.Dir(w.root)) != nil {
		return errPublish
	}
	return nil
}

func (w *workspace) result(op, prev string, value any) report {
	list := make([]string, 0, len(w.files))
	for sha := range w.files {
		list = append(list, sha)
	}
	slices.Sort(list)
	profile := ""
	if w.demo != nil && w.demo.static {
		profile = "static"
	}
	return report{Profile: profile, Demo: w.demo != nil, Operation: op, SHA: w.active, Original: w.original, Previous: prev, Backups: list, Result: value}
}

func (w *workspace) prepare(ctx context.Context, path string, r request) (any, error) {
	source, mode := w.working, os.FileMode(0400)
	pin := r.pin
	switch r.op {
	case "demo":
		return nil, w.demo.seed(path)
	case "init":
		source = r.source
		fi, err := os.Lstat(source)
		if err != nil || (fi.Mode() != 0400 && fi.Mode() != 0600) || !noSidecars(source) {
			return nil, errPath
		}
		mode = fi.Mode()
	case "rollback":
		source, pin = w.files[r.to], r.to
		if source == "" || r.to == w.active {
			return nil, errPin
		}
	}
	if err := copyPinned(ctx, source, path, pin, mode); err != nil {
		return nil, err
	}
	if !noSidecars(source) {
		return nil, errPath
	}
	if r.op == "edit" {
		return changeCandidate(ctx, path, r.edit, w.demo, pin)
	}
	return nil, nil
}

func execute(ctx context.Context, r request) (report, error) {
	var empty report
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	w := newWorkspace(r.root)
	init := r.op == "init" || r.op == "demo"
	if init {
		if privateDir(filepath.Dir(r.root), false) != nil || (r.op == "init" && (privateDir(filepath.Dir(r.source), false) != nil || !noSidecars(r.source))) {
			return empty, errPath
		}
		if os.Mkdir(r.root, 0700) != nil {
			return empty, errPath
		}
	}
	dir, err := locked(r.root)
	if err != nil {
		return empty, err
	}
	defer dir.Close()
	published := false
	if init {
		// Only entries created by this operation can be removed. Never
		// recursively remove an unexpected name or an existing workspace.
		defer func() {
			if !published {
				for _, file := range w.files {
					_ = os.Remove(file)
				}
				_ = os.Remove(filepath.Join(w.root, marker))
				_ = os.Remove(w.backups)
				_ = os.Remove(filepath.Dir(w.working))
				_ = os.Remove(w.root)
			}
		}()
		if err = w.initRoot(ctx, r.pin, r.op == "demo", r.static); err != nil {
			return empty, err
		}
		r.pin = w.original
	} else {
		if err = w.read(ctx); err != nil {
			return empty, err
		}
		if r.op == "status" {
			return w.result("status", "", nil), nil
		}
		if r.pin != w.active {
			return empty, errPin
		}
	}
	tmp, err := os.MkdirTemp(w.root, ".pending-")
	if err != nil {
		return empty, errPublish
	}
	candidate := filepath.Join(tmp, "noust.db")
	defer func() {
		for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
			_ = os.Remove(candidate + suffix)
		}
		_ = os.Remove(tmp)
	}()
	value, err := w.prepare(ctx, candidate, r)
	if err != nil {
		return empty, err
	}
	if !only(tmp, "noust.db") || seal(candidate) != nil {
		return empty, errPublish
	}
	if err = validate(ctx, candidate, w.demo); err != nil {
		return empty, err
	}
	sha, err := stream(ctx, candidate, 0400, io.Discard)
	if err != nil {
		return empty, err
	}
	if (init && sha != r.pin) || (r.op == "rollback" && sha != r.to) {
		return empty, errPin
	}
	if w.demo != nil {
		if err = w.demo.verify(ctx, candidate, sha); err != nil || !w.demo.validHistory() {
			return empty, errDemo
		}
	}
	if !init && w.files[sha] == "" {
		// Cancellation after the new backup is synced but before the
		// switch is still a failed edit, not a new rollback point.
		defer func() {
			if file := w.files[sha]; !published && file != "" {
				_ = os.Remove(file)
				_ = syncDir(w.backups)
			}
		}()
	}
	if err = w.remember(ctx, candidate, sha); err != nil {
		return empty, err
	}
	if identity, err := binding(w.root); err != nil || identity != w.identity {
		return empty, errPath
	}
	if init {
		if !only(filepath.Dir(w.working)) {
			return empty, errPath
		}
	} else {
		current, err := stream(ctx, w.working, 0400, io.Discard)
		if err != nil || current != r.pin || !only(filepath.Dir(w.working), "noust.db") {
			return empty, errPin
		}
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	if os.Rename(candidate, w.working) != nil {
		return empty, errPublish
	}
	published = true
	previous := w.active
	w.active = sha
	if syncDir(filepath.Dir(w.working)) != nil {
		return empty, errDurability
	}
	return w.result(r.op, previous, value), nil
}
