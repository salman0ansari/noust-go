// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && cgo

package scopesession

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
)

// Build an entirely synthetic, closed generation of the pinned fixture.
func writeGeneration(t *testing.T, root, change string) [32]byte {
	t.Helper()
	file := filepath.Join(root, "next.db")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, name := range []string{"schema", "seeds", "profiles"} {
		data, err := os.ReadFile(filepath.Join("..", "accesssnapshot", "testdata", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(data)); err != nil {
			t.Fatal(err)
		}
	}
	if change != "" {
		if _, err = db.Exec(change); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(file, filepath.Join(root, accesssnapshot.Filename)); err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func fixture(t *testing.T) Binding {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return Binding{Request: accesssnapshot.Request{
		Root: root, SHA256: writeGeneration(t, root, ""), AccountID: 102, Kind: accesssnapshot.Service,
		TeamID: 1, ProjectID: 11, EnvironmentID: 111, AppID: 1002, Domain: "worker.example.test",
		ServiceID: 2002, ServiceName: "worker.service",
	}, Permission: accessgo.AppsOperate}
}

var limits = Limits{Window: 120 * time.Second, Idle: 90 * time.Second, Absolute: 240 * time.Second, Capacity: 2}

type clock struct{ second atomic.Int64 }

func (c *clock) now() time.Time { return time.Unix(1000+c.second.Load(), 0) }

func harness(t *testing.T, b Binding, l Limits, loader resolver) (*Store, *clock) {
	t.Helper()
	c := new(clock)
	// Repeated bytes check that even a stale test draw is not reissued.
	s, err := newStore(b, l, c.now, bytes.NewReader(bytes.Repeat([]byte{17}, 32*64)), loader)
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func issued(t *testing.T, s *Store) Token {
	t.Helper()
	h, err := s.Issue(context.Background())
	if err != nil || h == (Token{}) {
		t.Fatal("expected a fresh handle")
	}
	return h
}

func TestPinnedLifecycle(t *testing.T) {
	b := fixture(t)
	data, err := os.ReadFile("testdata/lifecycle.json")
	if err != nil {
		t.Fatal(err)
	}
	var reference struct {
		Source string
		Traces []struct {
			Name  string
			Steps []struct {
				Second int64
				Action string
				Index  int
				Python bool
			}
		}
	}
	if err = json.Unmarshal(data, &reference); err != nil {
		t.Fatal(err)
	}
	if reference.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(reference.Traces) != 8 {
		t.Fatal("unexpected reference")
	}
	total, strict := 0, 0
	for _, trace := range reference.Traces {
		t.Run(trace.Name, func(t *testing.T) {
			s, c := harness(t, b, limits, accesssnapshot.Load)
			handles := []Token{issued(t, s)}
			ctx := context.Background()
			for _, step := range trace.Steps {
				total++
				c.second.Store(step.Second)
				h := handles[step.Index]
				var got bool
				switch step.Action {
				case "use":
					got = s.Use(ctx, h, b) == nil
				case "rotate":
					next, err := s.Rotate(ctx, h, b)
					if err == nil {
						if next == h || next == (Token{}) {
							t.Fatal("rotation did not replace handle")
						}
						handles = append(handles, next)
						got = true
					} else if err != ErrNotDue || next != (Token{}) {
						t.Fatal("unexpected renewal outcome")
					}
				case "revoke":
					s.Revoke(h)
					got = true
				default:
					t.Fatal("unknown trace action")
				}
				// Go expires exactly at idle and gives no old-token grace.
				if trace.Name == "idle-boundary" && step.Second == 90 || trace.Name == "renewal" && step.Second == 61 {
					if !step.Python || got {
						t.Fatal("strict boundary lost")
					}
					strict++
				} else if got != step.Python {
					t.Fatalf("reference mismatch at second %d", step.Second)
				}
			}
		})
	}
	if total != 29 || strict != 2 {
		t.Fatal("incomplete trace coverage")
	}
}

func TestExactSubject(t *testing.T) {
	b := fixture(t)
	s, err := New(b, limits)
	if err != nil {
		t.Fatal(err)
	}
	h := issued(t, s)
	ctx := context.Background()
	if s.Use(ctx, h, b) != nil {
		t.Fatal("expected verified binding")
	}
	for _, change := range []func(*Binding){
		func(x *Binding) { x.Request.AccountID = 101 },
		func(x *Binding) { x.Request.ServiceID = 2004 },
		func(x *Binding) { x.Request.ServiceName = "next.service" },
		func(x *Binding) { x.Request.ProjectID = 12 },
		func(x *Binding) { x.Request.TeamID = 2 },
		func(x *Binding) { x.Request.EnvironmentID = 112 },
		func(x *Binding) { x.Request.AppID = 1004 },
		func(x *Binding) { x.Request.Domain = "next.example.test" },
		func(x *Binding) { x.Request.Kind = accesssnapshot.Application },
		func(x *Binding) { x.Request.SHA256[0] ^= 1 },
		func(x *Binding) { x.Request.Root += "other" },
		func(x *Binding) { x.Permission = accessgo.AppsRead },
	} {
		wrong := b
		change(&wrong)
		if s.Use(ctx, h, wrong) != ErrDenied {
			t.Fatal("used outside the binding")
		}
		if next, err := s.Rotate(ctx, h, wrong); next != (Token{}) || err != ErrDenied {
			t.Fatal("rotated across scope")
		}
	}
	other, _ := New(b, limits)
	if other.Use(ctx, h, b) != ErrDenied || s.Use(ctx, Token{}, b) != ErrDenied {
		t.Fatal("unknown token accepted")
	}
	if s.Use(ctx, h, b) != nil {
		t.Fatal("unrelated rejection extended or revoked another family")
	}
	for _, id := range []int64{101, 103} {
		wrong := b
		wrong.Request.AccountID = id
		denied, err := New(wrong, limits)
		if err != nil {
			t.Fatal(err)
		}
		if token, err := denied.Issue(ctx); err != ErrDenied || token != (Token{}) {
			t.Fatal("issued without active permission")
		}
	}
}

func TestCurrentPolicyAndRevision(t *testing.T) {
	for name, update := range map[string]string{
		"disabled":      "UPDATE accounts SET status='disabled' WHERE id=102",
		"grant removed": "DELETE FROM access_bindings WHERE account_id=102",
		"different pin": "UPDATE teams SET name='Changed' WHERE id=1",
	} {
		t.Run(name, func(t *testing.T) {
			b := fixture(t)
			s, c := harness(t, b, limits, accesssnapshot.Load)
			a, other := issued(t, s), issued(t, s)
			path := filepath.Join(b.Request.Root, accesssnapshot.Filename)
			original, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			changed := b
			changed.Request.SHA256 = writeGeneration(t, b.Request.Root, update)
			if changed == b {
				t.Fatal("unchanged input")
			}
			ctx := context.Background()
			c.second.Store(60)
			if next, err := s.Rotate(ctx, a, b); next != (Token{}) || err != ErrDenied {
				t.Fatal("stale rotation")
			}
			if s.Use(ctx, other, b) != ErrDenied {
				t.Fatal("sibling session survived stale policy")
			}
			current, _ := New(changed, limits)
			_, err := current.Issue(ctx)
			if (err == nil) != (name == "different pin") {
				t.Fatal("fresh policy mismatch")
			}
			// A restored original revision must not resurrect a stale family.
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if s.Use(ctx, a, b) != ErrDenied || s.Use(ctx, other, b) != ErrDenied {
				t.Fatal("old generation resurrected")
			}
		})
	}
}

func TestBoundedHistoryAndSecrecy(t *testing.T) {
	b := fixture(t)
	l := limits
	l.Absolute = 30 * time.Minute
	s, c := harness(t, b, l, accesssnapshot.Load)
	ctx := context.Background()
	h, other := issued(t, s), issued(t, s)
	if h == other {
		t.Fatal("repeated test entropy recycled token")
	}
	for _, value := range []any{h, b, s} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%x"} {
			if fmt.Sprintf(format, value) != "[redacted]" {
				t.Fatal("unredacted formatting")
			}
		}
		if out, err := json.Marshal(value); err != nil || string(out) != "null" {
			t.Fatal("unredacted JSON")
		}
	}
	if _, exists := s.state.byDigest[h.secret]; exists || s.state.byDigest[sha256.Sum256(h.secret[:])] == nil {
		t.Fatal("store retained wrong key")
	}
	if x, err := s.Issue(ctx); x != (Token{}) || err != ErrDenied {
		t.Fatal("capacity exceeded")
	}
	first := h
	for i := 1; i <= maxRotations; i++ {
		c.second.Store(int64(i * 60))
		next, err := s.Rotate(ctx, h, b)
		if err != nil {
			t.Fatal(err)
		}
		if s.Use(ctx, h, b) != ErrDenied {
			t.Fatal("accepted retired handle")
		}
		h = next
	}
	if len(s.state.byDigest) != maxRotations+1 || s.state.count != 1 || s.Use(ctx, other, b) != ErrDenied {
		t.Fatal("unbounded lineage or stale family")
	}
	c.second.Add(60)
	if _, err := s.Rotate(ctx, h, b); err != ErrDenied || len(s.state.byDigest) != 0 {
		t.Fatal("lineage bound ignored")
	}
	if next := issued(t, s); next == first || s.Use(ctx, first, b) != ErrDenied {
		t.Fatal("recycled revoked token")
	}
}

// Stall a completed policy read to exercise the precise race between
// validation and the state transition. No timing assumptions or sleeps.
func TestPendingChecks(t *testing.T) {
	b := fixture(t)
	for _, race := range []string{"revoke-use", "revoke-rotate", "revoke-all-issue", "rotate-use", "deadline", "cancel", "read-error", "clock-backwards"} {
		t.Run(race, func(t *testing.T) {
			ready, release := make(chan struct{}), make(chan struct{})
			var pause atomic.Bool
			load := func(ctx context.Context, r accesssnapshot.Request) (accesssnapshot.Snapshot, error) {
				policy, err := accesssnapshot.Load(ctx, r)
				if pause.CompareAndSwap(true, false) {
					close(ready)
					<-release
					if race == "read-error" {
						return accesssnapshot.Snapshot{}, ctx.Err()
					}
				}
				return policy, err
			}
			s, c := harness(t, b, limits, load)
			h := issued(t, s)
			c.second.Store(60)
			pause.Store(true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				switch race {
				case "revoke-rotate":
					_, err := s.Rotate(ctx, h, b)
					result <- err
				case "revoke-all-issue":
					_, err := s.Issue(ctx)
					result <- err
				default:
					result <- s.Use(ctx, h, b)
				}
			}()
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("check did not reach fixture read")
			}
			var next Token
			var err error
			switch race {
			case "revoke-use", "revoke-rotate":
				s.Revoke(h)
			case "revoke-all-issue":
				s.RevokeAll()
			case "rotate-use":
				next, err = s.Rotate(ctx, h, b)
			case "cancel":
				cancel()
				s.RevokeAll()
			case "read-error":
				cancel()
			case "deadline":
				c.second.Store(120)
			case "clock-backwards":
				c.second.Store(59)
			}
			close(release)
			if got := <-result; got != ErrDenied || err != nil {
				t.Fatal("in-flight operation survived state change")
			}
			if s.Use(context.Background(), h, b) != ErrDenied {
				t.Fatal("stale operation revived session")
			}
			if race == "rotate-use" && s.Use(ctx, next, b) != nil {
				t.Fatal("winner lost its valid binding")
			}
		})
	}
}

func TestConcurrentRotationAndRevocation(t *testing.T) {
	ctx := context.Background()
	b := fixture(t)
	s, c := harness(t, b, limits, accesssnapshot.Load)
	old, other := issued(t, s), issued(t, s)
	c.second.Store(60)
	start := make(chan struct{})
	results := make(chan Token, 12)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if next, err := s.Rotate(ctx, old, b); err == nil {
				results <- next
			} else if err != ErrDenied {
				t.Error("unexpected rotation error")
			}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	if len(results) != 1 {
		t.Fatal("expected one rotation winner")
	}
	next := <-results
	if s.Use(ctx, old, b) != ErrDenied || s.Use(ctx, next, b) != nil {
		t.Fatal("rotation result inconsistent")
	}
	copied := *s
	copied.Revoke(old)
	if s.Use(ctx, next, b) != ErrDenied || s.Use(ctx, other, b) != nil {
		t.Fatal("wrong family revoked")
	}
	s.RevokeAll()
	if copied.Use(ctx, other, b) != ErrDenied {
		t.Fatal("revocation not shared")
	}
}

func TestSourceFailureAndBounds(t *testing.T) {
	b := fixture(t)
	ctx := context.Background()
	for _, l := range []Limits{
		{}, {time.Minute, time.Minute, time.Hour, -1}, {time.Minute, time.Minute, time.Hour, maxFamilies + 1},
		{time.Minute, time.Minute, 13 * time.Hour, 1}, {time.Minute, 2 * time.Minute, time.Minute, 1},
		{2 * time.Minute, time.Minute, time.Minute, 1}, {time.Second, time.Minute, time.Minute, 1},
	} {
		if _, err := New(b, l); err != ErrDenied {
			t.Fatal("invalid limits")
		}
	}
	bad := b
	bad.Permission = accessgo.AccountsManage
	if _, err := New(bad, limits); err != ErrDenied {
		t.Fatal("unsupported permission")
	}
	var zero Store
	if _, err := zero.Issue(ctx); err != ErrDenied || zero.Use(ctx, Token{}, b) != ErrDenied {
		t.Fatal("zero store")
	}
	zero.RevokeAll()
	zero.Revoke(Token{})
	for _, data := range [][]byte{nil, {1, 2, 3}, make([]byte, 32)} {
		s, err := newStore(b, limits, time.Now, bytes.NewReader(data), accesssnapshot.Load)
		if err != nil {
			t.Fatal(err)
		}
		if h, err := s.Issue(ctx); h != (Token{}) || err != ErrDenied || len(s.state.byDigest) != 0 {
			t.Fatal("entropy failure recorded")
		}
	}
	s, c := harness(t, b, limits, accesssnapshot.Load)
	h := issued(t, s)
	c.second.Store(60)
	s.state.entropy = bytes.NewReader(nil)
	if next, err := s.Rotate(ctx, h, b); err != ErrDenied || next != (Token{}) {
		t.Fatal("rotation accepted failed entropy")
	}
	if s.Use(ctx, h, b) != nil {
		t.Fatal("failed rotation published partial state")
	}
	s.state.now = func() time.Time { return time.Time{} }
	if s.Use(ctx, h, b) != ErrDenied || s.state.count != 0 {
		t.Fatal("unavailable clock")
	}
}

type lateReader struct{ clock *clock }

func (l lateReader) Read(dst []byte) (int, error) {
	l.clock.second.Store(120)
	for i := range dst {
		dst[i] = 9
	}
	return len(dst), nil
}

func TestDeadlineDuringRotationAndConcurrentCapacity(t *testing.T) {
	b := fixture(t)
	s, c := harness(t, b, limits, accesssnapshot.Load)
	ctx := context.Background()
	h := issued(t, s)
	c.second.Store(60)
	s.state.entropy = lateReader{c}
	if next, err := s.Rotate(ctx, h, b); err != ErrDenied || next != (Token{}) || s.state.count != 0 {
		t.Fatal("rotation crossed the current deadline")
	}

	s, c = harness(t, b, limits, accesssnapshot.Load)
	var wg sync.WaitGroup
	start := make(chan struct{})
	var successes atomic.Int64
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := s.Issue(ctx); err == nil {
				successes.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if int(successes.Load()) != limits.Capacity || s.state.count != limits.Capacity || len(s.state.byDigest) != limits.Capacity {
		t.Fatal("concurrent issue exceeded capacity")
	}
	c.second.Store(120)
	_ = issued(t, s)
	if s.state.count != 1 {
		t.Fatal("expired records did not release capacity")
	}
}
