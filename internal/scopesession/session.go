// SPDX-License-Identifier: AGPL-3.0-or-later

// Package scopesession models bounded session lifetimes for one already
// identified synthetic subject. It is not a login, cookie or authorization
// endpoint; only a pinned accesssnapshot fixture can supply policy facts.
package scopesession

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
)

var (
	// ErrDenied intentionally does not distinguish missing, expired,
	// revoked, stale or unknown subjects. It never wraps a source error.
	ErrDenied = errors.New("synthetic session unavailable")
	ErrNotDue = errors.New("session renewal not due")
)

// Binding fixes both identity and the exact operation's permission.
// It contains no caller-supplied role or permission grant.
type Binding struct {
	Request    accesssnapshot.Request
	Permission accessgo.Permission
}

func (b Binding) permitted() bool {
	switch b.Permission {
	case accessgo.AppsRead, accessgo.AppsOperate, accessgo.AppsDeploy:
		return b.Request.AccountID > 0 && b.Request.SHA256 != [32]byte{} && b.Request.Root != ""
	}
	return false
}

// Token is an opaque, process-local value. There is deliberately no
// wire representation, raw accessor, parser or cross-store import.
type Token struct{ secret [32]byte }

// Avoid exposing a token, subject or fixture details by ordinary formatting
// or JSON serialization. Nothing in this package logs an identifier.
func (Token) Format(s fmt.State, _ rune)     { io.WriteString(s, "[redacted]") }
func (Binding) Format(s fmt.State, _ rune)   { io.WriteString(s, "[redacted]") }
func (Store) Format(s fmt.State, _ rune)     { io.WriteString(s, "[redacted]") }
func (Token) MarshalJSON() ([]byte, error)   { return []byte("null"), nil }
func (Binding) MarshalJSON() ([]byte, error) { return []byte("null"), nil }
func (Store) MarshalJSON() ([]byte, error)   { return []byte("null"), nil }

// Limits stay fixed for this synthetic run. Use a fresh store when they
// change. Rotation never restarts the absolute clock.
type Limits struct {
	Window, Idle, Absolute time.Duration
	Capacity               int
}

const (
	maxFamilies      = 256
	maxRotations     = 8
	activityThrottle = 30 * time.Second
)

// Store has one immutable binding. Copies share revocation state. Its zero
// value and an empty token deny all checks.
type Store struct{ state *state }

type digest [sha256.Size]byte

type family struct {
	created, issued, active time.Time
	// Predecessors are indexed only to support logout via a retired token.
	keys    [maxRotations + 1]digest
	current int
}

type resolver func(context.Context, accesssnapshot.Request) (accesssnapshot.Snapshot, error)

type state struct {
	mu                 sync.Mutex
	binding            Binding
	limits             Limits
	now                func() time.Time
	entropy            io.Reader
	load               resolver
	last               time.Time
	generation, serial uint64
	count              int
	byDigest           map[digest]*family
}

// New binds a synthetic test run, not an authenticated actor. No session
// is issued until the checked fixture confirms the exact permission.
func New(b Binding, l Limits) (*Store, error) {
	return newStore(b, l, time.Now, rand.Reader, accesssnapshot.Load)
}

// The clock, entropy and loader seams are private: tests can model a deadline
// or cancellation in flight, while callers cannot install trust overrides.
func newStore(b Binding, l Limits, now func() time.Time, entropy io.Reader, load resolver) (*Store, error) {
	if !b.permitted() || l.Capacity < 1 || l.Capacity > maxFamilies ||
		l.Window < time.Minute || l.Idle < time.Minute || l.Absolute > 12*time.Hour ||
		l.Window > l.Absolute || l.Idle > l.Absolute || now == nil || entropy == nil || load == nil {
		return nil, ErrDenied
	}
	return &Store{&state{binding: b, limits: l, now: now, entropy: entropy, load: load, byDigest: make(map[digest]*family)}}, nil
}

func (s *state) clear() {
	clear(s.byDigest)
	s.count = 0
	s.generation++
}

func (s *state) drop(f *family) {
	for _, d := range f.keys[:f.current+1] {
		delete(s.byDigest, d)
	}
	s.count--
}

// Advance while holding mu. A missing or backwards clock invalidates all
// families. Never allow rollback to bring an expired session back to life.
func (s *state) advance() (time.Time, bool) {
	now := s.now()
	if now.IsZero() || now.Before(s.last) {
		s.clear()
		return time.Time{}, false
	}
	s.last = now
	for key, f := range s.byDigest {
		if key == f.keys[f.current] && (now.Sub(f.created) >= s.limits.Absolute ||
			now.Sub(f.issued) >= s.limits.Window || now.Sub(f.active) >= s.limits.Idle) {
			s.drop(f)
		}
	}
	return now, true
}

func (s *state) mint() (Token, digest, bool) {
	// Domain-separate successive draws even if an injected test reader
	// repeats across a revoke. No generated token or random draw is stored.
	var seed [40]byte
	defer clear(seed[:])
	if _, err := io.ReadFull(s.entropy, seed[:32]); err != nil || [32]byte(seed[:32]) == [32]byte{} || s.serial == ^uint64(0) {
		return Token{}, digest{}, false
	}
	s.serial++
	binary.BigEndian.PutUint64(seed[32:], s.serial)
	t := Token{sha256.Sum256(seed[:])}
	d := sha256.Sum256(t.secret[:])
	if s.byDigest[d] != nil || t == (Token{}) {
		return Token{}, digest{}, false
	}
	return t, d, true
}

type action uint8

const (
	issue action = iota
	use
	rotate
)

// Issue starts a family if the bound fixture currently supports it.
func (s *Store) Issue(ctx context.Context) (Token, error) {
	if s == nil || s.state == nil {
		return Token{}, ErrDenied
	}
	return s.check(ctx, issue, Token{}, s.state.binding)
}

// Use revalidates the exact binding and updates activity on success only.
func (s *Store) Use(ctx context.Context, token Token, b Binding) error {
	_, err := s.check(ctx, use, token, b)
	return err
}

// Rotate replaces a current token at half its window. Only one concurrent
// caller wins; the predecessor has no grace period or successor lookup.
func (s *Store) Rotate(ctx context.Context, token Token, b Binding) (Token, error) {
	return s.check(ctx, rotate, token, b)
}

func (s *state) eligible(a action, d digest) bool {
	if a == issue {
		return s.count < s.limits.Capacity
	}
	f := s.byDigest[d]
	return f != nil && f.keys[f.current] == d
}

func (store *Store) check(ctx context.Context, a action, t Token, b Binding) (Token, error) {
	if store == nil || store.state == nil || ctx == nil || ctx.Err() != nil || store.state.binding != b {
		return Token{}, ErrDenied
	}
	s := store.state
	d := sha256.Sum256(t.secret[:])
	s.mu.Lock()
	_, ok := s.advance()
	generation := s.generation
	ok = ok && s.eligible(a, d)
	s.mu.Unlock()
	if !ok {
		return Token{}, ErrDenied
	}

	// Never hold the session lock during fixture I/O. Re-check the current
	// digest, generation, capacity and time *after* the read, so a delayed
	// success cannot undo logout, expiry or a competing rotation.
	policy, err := s.load(ctx, b.Request)
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.generation {
		return Token{}, ErrDenied
	}
	if err != nil || !policy.Can(b.Request, b.Permission) {
		// Every family here has this same immutable subject and revision.
		s.clear()
		return Token{}, ErrDenied
	}
	now, ok := s.advance()
	if !ok || !s.eligible(a, d) || ctx.Err() != nil {
		return Token{}, ErrDenied
	}
	f := s.byDigest[d]
	if a == use {
		if now.Sub(f.active) >= activityThrottle {
			f.active = now
		}
		return Token{}, nil
	}
	if a == rotate {
		if now.Sub(f.issued) < s.limits.Window/2 {
			return Token{}, ErrNotDue
		}
		if f.current == maxRotations {
			s.drop(f)
			return Token{}, ErrDenied
		}
	}
	next, key, ok := s.mint()
	if !ok {
		return Token{}, ErrDenied
	}
	now, ok = s.advance()
	if !ok || !s.eligible(a, d) || ctx.Err() != nil {
		return Token{}, ErrDenied
	}
	if a == issue {
		f = &family{created: now, active: now}
		s.count++
	} else {
		f.current++
		if now.Sub(f.active) >= activityThrottle {
			f.active = now
		}
	}
	f.issued = now
	f.keys[f.current] = key
	s.byDigest[key] = f
	return next, nil
}

// Revoke ends one family via any of its issued tokens, even a retired one.
func (s *Store) Revoke(t Token) {
	if s == nil || s.state == nil {
		return
	}
	st := s.state
	st.mu.Lock()
	defer st.mu.Unlock()
	if f := st.byDigest[sha256.Sum256(t.secret[:])]; f != nil {
		st.drop(f)
	}
}

// RevokeAll invalidates all families and outstanding checks in this store.
// It does not revoke another store or perform account-wide revocation.
func (s *Store) RevokeAll() {
	if s == nil || s.state == nil {
		return
	}
	st := s.state
	st.mu.Lock()
	defer st.mu.Unlock()
	st.clear()
}
