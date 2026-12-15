// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package scopesession

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
	"github.com/salman0ansari/noust-go/internal/sessionstore"
)

// Durable reuses Store's synthetic transitions, persisting only the digest
// lineage and its clocks. Tokens never gain an import/export representation.
// Copies share a checkpoint and close state. Other handles must use CAS.
type Durable struct{ state *authority }

type authority struct {
	mu      sync.Mutex
	root    string
	binding Binding
	limits  Limits
	scope   [32]byte
	rev     sessionstore.Revision
	now     func() time.Time
	closed  bool
}

func (Durable) Format(w fmt.State, _ rune)   { io.WriteString(w, "[redacted]") }
func (Durable) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// CreateDurable initializes an empty, dedicated private directory after a
// successful policy check. It does not create a login or issue a token.
func CreateDurable(ctx context.Context, root string, b Binding, l Limits) (*Durable, error) {
	return durable(ctx, root, b, l, nil, time.Now)
}

// OpenDurable requires the independently retained latest revision and the
// original binding and limits. Reopening can retire expired families.
func OpenDurable(ctx context.Context, root string, b Binding, l Limits, expected sessionstore.Revision) (*Durable, error) {
	return durable(ctx, root, b, l, &expected, time.Now)
}

func durable(ctx context.Context, root string, b Binding, l Limits, prior *sessionstore.Revision, now func() time.Time) (*Durable, error) {
	if ctx == nil || ctx.Err() != nil || !utf8.ValidString(b.Request.Root) || !utf8.ValidString(b.Request.ServiceName) || !utf8.ValidString(b.Request.Domain) {
		return nil, ErrDenied
	}
	// Hash the request itself, not Binding.MarshalJSON, which redacts it.
	data, err := json.Marshal([]any{"scope-v1", b.Request, b.Permission, l})
	if err != nil {
		return nil, ErrDenied
	}
	a := &authority{root: root, binding: b, limits: l, scope: sha256.Sum256(data), now: now}
	s, err := newStore(b, l, now, rand.Reader, accesssnapshot.Load)
	if err != nil {
		return nil, ErrDenied
	}
	var n int
	var priorTime int64
	if prior != nil {
		x, err := sessionstore.Read(root, *prior, a.scope)
		if err != nil || !restore(s.state, x) {
			return nil, ErrDenied
		}
		a.rev = *prior
		n = len(x.Families)
		priorTime = x.LastNS
	}
	policy, err := accesssnapshot.Load(ctx, b.Request)
	if ctx.Err() != nil {
		return nil, ErrDenied
	}
	_, ok := s.state.advance()
	if !ok || err != nil || !policy.Can(b.Request, b.Permission) {
		// A verified checkpoint was observed stale. Invalidate all families
		// even if the old fixture or wall clock is later restored. The old
		// pin must not reopen; recovery requires a fresh empty root.
		if prior != nil && n > 0 {
			s.RevokeAll()
			if _, err := a.replace(s.state); err != nil {
				return nil, ErrDenied
			}
		}
		return nil, ErrDenied
	}
	if prior == nil {
		a.rev, err = sessionstore.Create(root, a.scope, s.state.last.UnixNano())
	} else if priorTime != s.state.last.UnixNano() || n != s.state.count {
		// Persist the latest observed wall clock without moving activity.
		// Otherwise a later restart could accept a time before this open.
		a.rev, err = a.replace(s.state)
	}
	if err != nil {
		return nil, ErrDenied
	}
	return &Durable{a}, nil
}

func (a *authority) replace(s *state) (sessionstore.Revision, error) {
	return sessionstore.Update(a.root, a.rev, a.scope, func(x *sessionstore.Image) error {
		*x = freeze(s, a.scope)
		return nil
	})
}

// Restore only already-checked digests, never raw values. The image codec
// enforces bounded, nonempty lineages with no duplicates or unused tails.
func restore(s *state, x sessionstore.Image) bool {
	if len(x.Families) > s.limits.Capacity {
		return false
	}
	s.last = time.Unix(0, x.LastNS).UTC()
	s.serial, s.generation = x.Serial, x.Generation
	for _, row := range x.Families {
		f := &family{created: time.Unix(0, row.CreatedNS).UTC(), issued: time.Unix(0, row.IssuedNS).UTC(),
			active: time.Unix(0, row.ActiveNS).UTC(), current: len(row.Keys) - 1}
		if f.current < 0 || f.current > maxRotations ||
			f.issued.Sub(f.created) < time.Duration(f.current)*(s.limits.Window/2) ||
			f.issued.Sub(f.active) >= activityThrottle ||
			s.last.Sub(f.created) >= s.limits.Absolute || s.last.Sub(f.issued) >= s.limits.Window ||
			s.last.Sub(f.active) >= s.limits.Idle {
			return false
		}
		for i, key := range row.Keys {
			f.keys[i] = key
			s.byDigest[key] = f
		}
		s.count++
	}
	return true
}

func freeze(s *state, scope [32]byte) sessionstore.Image {
	x := sessionstore.Image{Scope: scope, LastNS: s.last.UnixNano(), Serial: s.serial, Generation: s.generation}
	for key, f := range s.byDigest {
		if key != f.keys[f.current] {
			continue
		}
		row := sessionstore.Family{CreatedNS: f.created.UnixNano(), IssuedNS: f.issued.UnixNano(), ActiveNS: f.active.UnixNano()}
		for _, k := range f.keys[:f.current+1] {
			row.Keys = append(row.Keys, k)
		}
		x.Families = append(x.Families, row)
	}
	slices.SortFunc(x.Families, func(a, b sessionstore.Family) int { return bytes.Compare(a.Keys[0][:], b.Keys[0][:]) })
	return x
}

// Run one existing transition against the exact pinned generation.
// Never return a newly minted handle before publication is durable. Policy
// denials can clear families, so even a denied transition must be committed.
func (d *Durable) run(apply func(*Store) (Token, error)) (Token, error) {
	if d == nil || d.state == nil {
		return Token{}, ErrDenied
	}
	a := d.state
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return Token{}, ErrDenied
	}
	var result Token
	var outcome error
	next, err := sessionstore.Update(a.root, a.rev, a.scope, func(x *sessionstore.Image) error {
		s, err := newStore(a.binding, a.limits, a.now, rand.Reader, accesssnapshot.Load)
		if err != nil || !restore(s.state, *x) {
			return ErrDenied
		}
		if _, ok := s.state.advance(); ok {
			result, outcome = apply(s)
		} else {
			outcome = ErrDenied
		}
		*x = freeze(s.state, a.scope)
		return nil
	})
	if err != nil {
		a.closed = true
		return Token{}, ErrDenied
	}
	a.rev = next
	if outcome != nil {
		return Token{}, outcome
	}
	return result, nil
}

func (d *Durable) Issue(ctx context.Context) (Token, error) {
	return d.run(func(s *Store) (Token, error) { return s.Issue(ctx) })
}

func (d *Durable) Use(ctx context.Context, t Token, b Binding) error {
	_, err := d.run(func(s *Store) (Token, error) { return Token{}, s.Use(ctx, t, b) })
	return err
}

func (d *Durable) Rotate(ctx context.Context, t Token, b Binding) (Token, error) {
	return d.run(func(s *Store) (Token, error) { return s.Rotate(ctx, t, b) })
}

func (d *Durable) Revoke(t Token) error {
	_, err := d.run(func(s *Store) (Token, error) { s.Revoke(t); return Token{}, nil })
	return err
}

func (d *Durable) RevokeAll() error {
	_, err := d.run(func(s *Store) (Token, error) { s.RevokeAll(); return Token{}, nil })
	return err
}

// Revision may advance on denial and expiry too. It remains readable after
// Close. A stale competing handle's revision will no longer open.
func (d *Durable) Revision() sessionstore.Revision {
	if d == nil || d.state == nil {
		return sessionstore.Revision{}
	}
	d.state.mu.Lock()
	defer d.state.mu.Unlock()
	return d.state.rev
}

// Close releases the handle without revoking active families. Every
// successful transaction has already synced its data and directory.
func (d *Durable) Close() error {
	if d == nil || d.state == nil {
		return ErrDenied
	}
	d.state.mu.Lock()
	defer d.state.mu.Unlock()
	d.state.closed = true
	return nil
}
