// SPDX-License-Identifier: AGPL-3.0-or-later

package teamrolefixture

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const (
	marker  = ".noust-team-role-fixture-v1"
	state   = "roster.json"
	pending = ".roster-next"
	limit   = 8 << 10
)

var rootName = regexp.MustCompile(`^noust-team-role-fixture-[a-z0-9][a-z0-9-]{0,39}$`)

type ledgerImage struct {
	Schema     string   `json:"schema"`
	Generation int      `json:"generation"`
	Events     []Change `json:"events"`
}

func (i ledgerImage) replay() (roster, error) {
	if i.Schema != Schema || i.Events == nil || len(i.Events) > maxChanges || i.Generation != len(i.Events)+1 {
		return roster{}, ErrFixture
	}
	r := seededRoster()
	for _, actual := range i.Events {
		c, err := actual.normalized()
		if err != nil || c != actual {
			return roster{}, ErrFixture
		}
		o, err := evaluate(r, c)
		if err != nil || !o.allow || !o.change {
			return roster{}, ErrFixture
		}
		r = o.after
	}
	return r, nil
}

type lockedRoster struct {
	name        string
	parent, dir *os.File
	scope       string
	identity    string
}

func ownedPath(name string) bool {
	if len(name) > 1024 || filepath.Clean(name) != name || !strings.HasPrefix(name, "/tmp/") ||
		!rootName.MatchString(filepath.Base(name)) {
		return false
	}
	for a := filepath.Dir(name); a != "/"; a = filepath.Dir(a) {
		for _, prefix := range []string{"noust-team-role-fixture-", "noust-deploy-fixture-", "noust-artifact-fixture-",
			"noust-pg-backup-", "noust-pg-rehearsal-", "noust-static-stage-", "noust-static-artifact-", "noust-static-reuse-"} {
			if strings.HasPrefix(filepath.Base(a), prefix) {
				return false
			}
		}
	}
	return true
}

func child(p *os.File, n string) string { return fmt.Sprintf("/proc/self/fd/%d/%s", p.Fd(), n) }

func dirOwner(i os.FileInfo) bool {
	return i.Mode() == os.ModeDir|0700 && i.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Also reject real fixture markers after rename, without following links or
// treating a spelling as ownership of that ancestor.
func outsideOtherFixture(parent *os.File) bool {
	d, err := os.OpenFile(child(parent, "."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer func() { d.Close() }()
	for hop := 0; hop < 512; hop++ {
		for _, n := range []string{marker, ".noust-artifact-fixture-v1", ".noust-deploy-fixture-v1"} {
			if _, err := os.Lstat(child(d, n)); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		up, err := os.OpenFile(child(d, ".."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		a, ae := d.Stat()
		b, be := up.Stat()
		if ae != nil || be != nil || os.SameFile(a, b) {
			up.Close()
			return ae == nil && be == nil
		}
		d.Close()
		d = up
	}
	return false
}

func ownDir(p *os.File, n string) (*os.File, error) {
	q := child(p, n)
	i, err := os.Lstat(q)
	if err != nil || !dirOwner(i) {
		return nil, ErrFixture
	}
	d, err := os.OpenFile(q, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrFixture
	}
	j, err := d.Stat()
	pfi, pe := p.Stat()
	if err != nil || pe != nil || !dirOwner(j) || !os.SameFile(i, j) ||
		pfi.Sys().(*syscall.Stat_t).Dev != j.Sys().(*syscall.Stat_t).Dev {
		d.Close()
		return nil, ErrFixture
	}
	return d, nil
}

func (r *lockedRoster) close() {
	r.dir.Close()
	r.parent.Close()
}

func (r *lockedRoster) named() bool {
	p, err := protectedpath.OpenParent(r.name)
	if err != nil {
		return false
	}
	defer p.Close()
	i, ie := p.Stat()
	j, je := r.parent.Stat()
	named, ne := os.Lstat(child(p, filepath.Base(r.name)))
	held, he := r.dir.Stat()
	return ie == nil && je == nil && ne == nil && he == nil && os.SameFile(i, j) &&
		dirOwner(named) && os.SameFile(named, held) && outsideOtherFixture(p)
}

func (r *lockedRoster) markerScope(key string) string {
	if !ValidDigest(key) || !r.named() {
		return ""
	}
	i, err := r.dir.Stat()
	if err != nil {
		return ""
	}
	s := i.Sys().(*syscall.Stat_t)
	return commitDigest("noust/team-role-root/v1", fmt.Sprintf("%d:%d:%d\x00%s\x00%s", s.Uid, s.Dev, s.Ino, r.name, key))
}

func locked(ctx context.Context, name string, create bool) (*lockedRoster, error) {
	if ctx == nil || ctx.Err() != nil || !ownedPath(name) {
		return nil, ErrFixture
	}
	p, err := protectedpath.OpenParent(name)
	if err != nil {
		return nil, ErrFixture
	}
	if !outsideOtherFixture(p) || create && os.Mkdir(child(p, filepath.Base(name)), 0700) != nil {
		p.Close()
		return nil, ErrFixture
	}
	d, err := ownDir(p, filepath.Base(name))
	if err != nil {
		p.Close()
		return nil, ErrFixture
	}
	r := &lockedRoster{name: name, parent: p, dir: d}
	good := false
	defer func() {
		if !good {
			r.close()
		}
	}()
	if syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil || !r.named() {
		return nil, ErrFixture
	}
	if !create {
		if err := r.checkNames(); err != nil {
			return nil, err
		}
		m, err := readSmall(d, marker, 0400, 140)
		if err != nil {
			return nil, err
		}
		fields := strings.Split(strings.TrimSuffix(string(m), "\n"), " ")
		if len(fields) != 3 || fields[0] != "NTR1" {
			return nil, ErrFixture
		}
		r.scope = r.markerScope(fields[1])
		r.identity = "NTR1 " + fields[1] + " " + r.scope + "\n"
		if r.scope == "" || string(m) != r.identity {
			return nil, ErrFixture
		}
	}
	good = true
	return r, nil
}

func (r *lockedRoster) checkNames() error {
	d, err := ownDir(r.dir, ".")
	if err != nil {
		return err
	}
	defer d.Close()
	names, err := d.Readdirnames(3)
	if err != nil && !errors.Is(err, io.EOF) || len(names) != 2 ||
		!(names[0] == state && names[1] == marker || names[1] == state && names[0] == marker) {
		return ErrFixture // Includes a pending/uncertain commit. Never adopt.
	}
	return nil
}

func readSmall(d *os.File, name string, mode os.FileMode, max int) ([]byte, error) {
	at := child(d, name)
	before, err := os.Lstat(at)
	if err != nil || before.Size() <= 0 || before.Size() > int64(max) || before.Mode() != mode {
		return nil, ErrFixture
	}
	fi := before.Sys().(*syscall.Stat_t)
	if fi.Uid != uint32(os.Geteuid()) || fi.Nlink != 1 {
		return nil, ErrFixture
	}
	f, err := os.OpenFile(at, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrFixture
	}
	defer f.Close()
	held, err := f.Stat()
	dir, de := d.Stat()
	if err != nil || de != nil || !os.SameFile(held, before) || held.Mode() != mode ||
		held.Sys().(*syscall.Stat_t).Ctim != fi.Ctim || dir.Sys().(*syscall.Stat_t).Dev != fi.Dev {
		return nil, ErrFixture
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	last, le := os.Lstat(at)
	if err != nil || le != nil || len(raw) > max || int64(len(raw)) != before.Size() ||
		!os.SameFile(before, last) || last.Mode() != mode || last.Sys().(*syscall.Stat_t).Ctim != fi.Ctim {
		return nil, ErrFixture
	}
	return raw, nil
}

func writeSmall(dir *os.File, name string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(child(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return ErrFixture
	}
	n, err := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err != nil || syncErr != nil || closeErr != nil || n != len(data) {
		return ErrFixture
	}
	return nil
}

func canonical(v any) []byte {
	b, _ := json.Marshal(v)
	return append(b, '\n')
}

func (r *lockedRoster) image() (ledgerImage, roster, Revision, error) {
	var i ledgerImage
	id, ie := readSmall(r.dir, marker, 0400, 140)
	raw, err := readSmall(r.dir, state, 0600, limit)
	if !r.named() || ie != nil || string(id) != r.identity || err != nil || json.Unmarshal(raw, &i) != nil || !bytes.Equal(canonical(i), raw) {
		return ledgerImage{}, roster{}, Revision{}, ErrFixture
	}
	t, err := i.replay()
	if err != nil {
		return ledgerImage{}, roster{}, Revision{}, err
	}
	return i, t, r.revision(i), nil
}

func (r *lockedRoster) revision(i ledgerImage) Revision {
	return Revision{Schema: Schema, Generation: i.Generation,
		SHA256: commitDigest("noust/team-role-revision/v1", struct {
			Scope string
			Image ledgerImage
		}{r.scope, i})}
}

func (r *lockedRoster) review(i ledgerImage, t roster, g Revision, request Change) (Decision, ledgerImage, error) {
	p, err := decision(t, g, request)
	if err != nil {
		return Decision{}, ledgerImage{}, err
	}
	if p.Changed && len(i.Events) >= maxChanges {
		p.Allowed, p.Changed, p.Reason = false, false, "fixture_history_full"
		p.Before, p.After = nil, nil
	}
	if p.Changed {
		i.Generation++
		i.Events = append(i.Events, p.Request)
	}
	if p.Allowed {
		next := r.revision(i)
		p.Next = &next
	}
	p.SHA256 = commitDigest("noust/team-role-review/v1", p)
	return p, i, nil
}

func (r *lockedRoster) pinned(expected string) (ledgerImage, roster, Revision, error) {
	if !ValidDigest(expected) {
		return ledgerImage{}, roster{}, Revision{}, ErrRevision
	}
	i, t, g, err := r.image()
	if err != nil {
		return ledgerImage{}, roster{}, Revision{}, err
	}
	if g.SHA256 != expected {
		return ledgerImage{}, roster{}, Revision{}, ErrRevision
	}
	return i, t, g, nil
}

func Init(ctx context.Context, root string) (Revision, error) {
	r, err := locked(ctx, root, true)
	if err != nil {
		return Revision{}, err
	}
	defer r.close()
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil || ctx.Err() != nil {
		return Revision{}, ErrFixture
	}
	key := hex.EncodeToString(nonce[:])
	r.scope = r.markerScope(key)
	r.identity = "NTR1 " + key + " " + r.scope + "\n"
	i := ledgerImage{Schema: Schema, Generation: 1, Events: []Change{}}
	if r.scope == "" || writeSmall(r.dir, state, canonical(i), 0600) != nil ||
		writeSmall(r.dir, marker, []byte(r.identity), 0400) != nil ||
		r.dir.Sync() != nil || r.parent.Sync() != nil {
		return Revision{}, ErrFixture
	}
	_, _, g, err := r.image()
	if err != nil || r.checkNames() != nil {
		return Revision{}, ErrFixture
	}
	return g, nil
}

func Plan(ctx context.Context, root, revision string, request Change) (Decision, error) {
	r, err := locked(ctx, root, false)
	if err != nil {
		return Decision{}, err
	}
	defer r.close()
	i, t, g, err := r.pinned(revision)
	if err != nil {
		return Decision{}, err
	}
	p, _, err := r.review(i, t, g, request)
	return p, err
}

// Apply atomically publishes one synthetic event after re-evaluating the exact
// request under the same exclusive lease and current independent pin.
func Apply(ctx context.Context, root, revision, review string, request Change) (Applied, error) {
	if !ValidDigest(review) {
		return Applied{}, ErrReview
	}
	r, err := locked(ctx, root, false)
	if err != nil {
		return Applied{}, err
	}
	defer r.close()
	i, t, g, err := r.pinned(revision)
	if err != nil {
		return Applied{}, err
	}
	p, i, err := r.review(i, t, g, request)
	if err != nil {
		return Applied{}, err
	}
	if p.SHA256 != review {
		return Applied{}, ErrReview
	}
	if !p.Allowed {
		return Applied{}, ErrDenied
	}
	if !p.Changed {
		return Applied{Decision: p, Revision: g}, nil
	}
	if p.Next == nil || ctx.Err() != nil {
		return Applied{}, ErrFixture
	}
	raw := canonical(i)
	if len(raw) > limit || writeSmall(r.dir, pending, raw, 0600) != nil || r.dir.Sync() != nil {
		return Applied{}, ErrFixture
	}
	// Check the old pin again before replacing the exact, privately held
	// file. An uncertain write is deliberately not replayed or repaired.
	if _, _, old, err := r.image(); err != nil || old != g || ctx.Err() != nil ||
		os.Rename(child(r.dir, pending), child(r.dir, state)) != nil || r.dir.Sync() != nil {
		return Applied{}, ErrFixture
	}
	j, after, next, err := r.image()
	if err != nil || r.checkNames() != nil || !bytes.Equal(canonical(j), raw) || next != *p.Next || next.Generation != g.Generation+1 {
		return Applied{}, ErrFixture
	}
	got, err := observed(after, p.Request.Account, p.Request.Team)
	if err != nil || p.After == nil || got != *p.After {
		return Applied{}, ErrFixture
	}
	return Applied{Decision: p, Revision: next}, nil
}

type Applied struct {
	Decision Decision `json:"review"`
	Revision Revision `json:"new_revision"`
}

type Inspection struct {
	Revision Revision          `json:"revision"`
	Account  int64             `json:"account_id"`
	Team     int64             `json:"team_id"`
	Access   AccessObservation `json:"access"`
}

// Inspect is a read using the independently retained, exact current pin.
// It never falls back to a guess about an unrelated or old revision.
func Inspect(ctx context.Context, root, revision string, account, team int64) (Inspection, error) {
	r, err := locked(ctx, root, false)
	if err != nil {
		return Inspection{}, err
	}
	defer r.close()
	_, t, g, err := r.pinned(revision)
	if err != nil {
		return Inspection{}, err
	}
	o, err := observed(t, account, team)
	if err != nil {
		return Inspection{}, err
	}
	return Inspection{Revision: g, Account: account, Team: team, Access: o}, nil
}
