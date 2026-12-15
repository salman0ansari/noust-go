// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package scopesession

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/sessionstore"
)

func privateRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func lab(t *testing.T) (*Durable, Binding, *clock) {
	t.Helper()
	b := fixture(t)
	c := new(clock)
	d, err := durable(context.Background(), privateRoot(t), b, limits, nil, c.now)
	if err != nil {
		t.Fatal(err)
	}
	return d, b, c
}

func restart(t *testing.T, d *Durable) *Durable {
	t.Helper()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	a, rev := d.state, d.Revision()
	reopened, err := durable(context.Background(), a.root, a.binding, a.limits, &rev, a.now)
	if err != nil {
		t.Fatal(err)
	}
	return reopened
}

func start(t *testing.T, d *Durable) Token {
	t.Helper()
	h, err := d.Issue(context.Background())
	if err != nil || h == (Token{}) {
		t.Fatal("synthetic session not issued")
	}
	return h
}

func TestDurablePublicContract(t *testing.T) {
	ctx := context.Background()
	b := fixture(t)
	root := privateRoot(t)
	d, err := CreateDurable(ctx, root, b, limits)
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, d)
	if err := d.Use(ctx, h, b); err != nil {
		t.Fatal(err)
	}
	rev := d.Revision()
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	if d.Use(ctx, h, b) != ErrDenied {
		t.Fatal("closed authority still usable")
	}
	persisted, err := os.ReadFile(filepath.Join(root, "sessions.bin"))
	if err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256(h.secret[:])
	if !bytes.Contains(persisted, key[:]) {
		t.Fatal("missing digest")
	}
	for _, raw := range [][]byte{h.secret[:], []byte(hex.EncodeToString(h.secret[:])), []byte(b.Request.Root),
		b.Request.SHA256[:], []byte(b.Request.Domain), []byte(b.Request.ServiceName), []byte(b.Permission), []byte("fixture-b")} {
		if bytes.Contains(persisted, raw) {
			t.Fatal("persisted bearer or identifying data")
		}
	}
	d, err = OpenDurable(ctx, root, b, limits, rev)
	if err != nil || d.Use(ctx, h, b) != nil {
		t.Fatal("valid handle did not survive reopen")
	}
	if err = d.RevokeAll(); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenDurable(ctx, root, b, limits, rev); err != ErrDenied {
		t.Fatal("opened retired revision")
	}
	if restart(t, d).Use(ctx, h, b) != ErrDenied {
		t.Fatal("revocation lost on restart")
	}
}

func TestDurableRotationLogout(t *testing.T) {
	d, b, c := lab(t)
	ctx := context.Background()
	old, other := start(t, d), start(t, d)
	if _, err := d.Rotate(ctx, old, b); err != ErrNotDue {
		t.Fatal("premature renewal")
	}
	c.second.Store(60)
	next, err := d.Rotate(ctx, old, b)
	if err != nil {
		t.Fatal(err)
	}
	d = restart(t, d)
	if d.Use(ctx, old, b) != ErrDenied || d.Use(ctx, next, b) != nil {
		t.Fatal("token rotation lost")
	}
	if err = d.Revoke(old); err != nil {
		t.Fatal(err)
	}
	d = restart(t, d)
	if d.Use(ctx, next, b) != ErrDenied || d.Use(ctx, other, b) != nil {
		t.Fatal("wrong family revoked")
	}
	if err = d.RevokeAll(); err != nil {
		t.Fatal(err)
	}
	if restart(t, d).Use(ctx, other, b) != ErrDenied {
		t.Fatal("survived full revocation")
	}
}

func TestDurableDeadlines(t *testing.T) {
	ctx := context.Background()
	t.Run("idle", func(t *testing.T) {
		d, b, c := lab(t)
		h := start(t, d)
		c.second.Store(90)
		before := d.Revision()
		d = restart(t, d)
		if d.Revision() == before || d.Use(ctx, h, b) != ErrDenied {
			t.Fatal("reopen reset idle time")
		}
	})
	t.Run("absolute across rotations", func(t *testing.T) {
		d, b, c := lab(t)
		h := start(t, d)
		for _, second := range []int64{60, 120, 180} {
			c.second.Store(second)
			d = restart(t, d)
			next, err := d.Rotate(ctx, h, b)
			if err != nil {
				t.Fatal(err)
			}
			h = next
		}
		c.second.Store(239)
		d = restart(t, d)
		if d.Use(ctx, h, b) != nil {
			t.Fatal("expired before deadline")
		}
		c.second.Store(240)
		if restart(t, d).Use(ctx, h, b) != ErrDenied {
			t.Fatal("rotation restarted absolute lifetime")
		}
	})
	t.Run("clock regression", func(t *testing.T) {
		d, b, c := lab(t)
		h := start(t, d)
		c.second.Store(30)
		if err := d.Use(ctx, h, b); err != nil {
			t.Fatal(err)
		}
		root, rev := d.state.root, d.Revision()
		d.Close()
		for _, second := range []int64{29, 31} {
			c.second.Store(second)
			if _, err := durable(ctx, root, b, limits, &rev, c.now); err != ErrDenied {
				t.Fatal("clock anomaly reopened grant")
			}
		}
	})
}

func TestDurableBindingAndRevision(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	ctx := context.Background()
	root, rev := d.state.root, d.Revision()
	for _, change := range []func(*Binding){
		func(x *Binding) { x.Request.TeamID = 2 }, func(x *Binding) { x.Request.ServiceID = 2004 },
		func(x *Binding) { x.Request.AccountID = 101 }, func(x *Binding) { x.Request.SHA256[0] ^= 1 },
		func(x *Binding) { x.Permission = accessgo.AppsRead },
	} {
		wrong := b
		change(&wrong)
		if _, err := durable(ctx, root, wrong, limits, &rev, c.now); err != ErrDenied {
			t.Fatal("rebound identity or scope")
		}
	}
	other := limits
	other.Absolute += time.Minute
	if _, err := durable(ctx, root, b, other, &rev, c.now); err != ErrDenied {
		t.Fatal("extended deadline")
	}
	old, err := os.ReadFile(filepath.Join(root, "sessions.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Revoke(h); err != nil {
		t.Fatal(err)
	}
	latest := d.Revision()
	if err = os.WriteFile(filepath.Join(root, "sessions.bin"), old, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := durable(ctx, root, b, limits, &latest, c.now); err != ErrDenied {
		t.Fatal("accepted replayed pre-revocation copy")
	}
}

func TestDurablePolicyRetirement(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	ctx := context.Background()
	path := filepath.Join(b.Request.Root, "access-fixture.db")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeGeneration(t, b.Request.Root, "UPDATE accounts SET status='disabled' WHERE id=102")
	if d.Use(ctx, h, b) != ErrDenied {
		t.Fatal("stale access fixture")
	}
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	d = restart(t, d)
	if d.Use(ctx, h, b) != ErrDenied {
		t.Fatal("restored fixture resurrected session")
	}
	_ = start(t, d)
	root, rev := d.state.root, d.Revision()
	d.Close()
	writeGeneration(t, b.Request.Root, "DELETE FROM access_bindings WHERE account_id=102")
	if _, err := durable(ctx, root, b, limits, &rev, c.now); err != ErrDenied {
		t.Fatal("role loss ignored during reopen")
	}
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := durable(ctx, root, b, limits, &rev, c.now); err != ErrDenied {
		t.Fatal("closed stale checkpoint reactivated")
	}
}

func TestDurableCompetingHandles(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	rev := d.Revision()
	ctx := context.Background()
	other, err := durable(ctx, d.state.root, b, limits, &rev, c.now)
	if err != nil {
		t.Fatal(err)
	}
	c.second.Store(60)
	var wg sync.WaitGroup
	var wins atomic.Int32
	handles := []*Durable{d, other}
	for _, authority := range handles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := authority.Rotate(ctx, h, b); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("competing CAS produced multiple or no successors")
	}
	for _, authority := range handles {
		if authority.Use(ctx, h, b) != ErrDenied {
			t.Fatal("stale grant survived competing rotation")
		}
	}
}

func TestDurableInterruptedCommit(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	root, rev := d.state.root, d.Revision()
	// Simulate process loss after a revocation intent was synced but
	// before publishing the replacement. No older generation is eligible.
	_, err := sessionstore.Update(root, rev, d.state.scope, func(x *sessionstore.Image) error {
		x.Families = nil
		return sessionstore.ErrInvalid
	})
	if err == nil {
		t.Fatal("fault ignored")
	}
	if d.Use(context.Background(), h, b) != ErrDenied {
		t.Fatal("prior handle still usable")
	}
	if _, err := durable(context.Background(), root, b, limits, &rev, c.now); err != ErrDenied {
		t.Fatal("reopened old authorization")
	}
}

func TestDurableOpenAdvancesWallClockNotIdle(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	old := d.Revision()
	c.second.Store(40)
	d = restart(t, d)
	if d.Revision() == old {
		t.Fatal("did not persist observed clock")
	}
	c.second.Store(90)
	d = restart(t, d)
	if d.Use(context.Background(), h, b) != ErrDenied {
		t.Fatal("opening a store extended idle lifetime")
	}
}

func TestDurableBadClockAndStaleInput(t *testing.T) {
	d, b, c := lab(t)
	h := start(t, d)
	c.second.Store(42)
	d = restart(t, d)
	c.second.Store(41)
	if d.Use(context.Background(), h, b) != ErrDenied {
		t.Fatal("accepted clock regression")
	}
	c.second.Store(44)
	if restart(t, d).Use(context.Background(), h, b) != ErrDenied {
		t.Fatal("rollback invalidation lost")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CreateDurable(ctx, privateRoot(t), b, limits); err != ErrDenied {
		t.Fatal("cancelled creation")
	}
	b.Request.AccountID = 103
	if _, err := CreateDurable(context.Background(), privateRoot(t), b, limits); err != ErrDenied {
		t.Fatal("created for disabled subject")
	}
}
