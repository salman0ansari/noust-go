// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package control

import (
	"context"
	"errors"
	"sync"
)

// This is the only adapter. It models a single isolated site, holds no
// paths or program names and interacts with neither a store nor an OS.
type fakeSite struct {
	lock      sync.Mutex
	inv       Inventory
	events    []string
	bad       map[string]bool
	unhealthy map[ReleaseID]bool
	onStep    func(string)
	next      int64
	attempts  []fakeAttempt
	finished  int
}

type fakeAttempt struct {
	ID        int64
	Status    string
	Cancelled bool
	Trigger   Trigger
	Operation Operation
}

func newSite() *fakeSite {
	return &fakeSite{
		inv: inventory(), bad: map[string]bool{}, unhealthy: map[ReleaseID]bool{},
		next: 23, attempts: []fakeAttempt{{ID: 22, Status: "success"}, {ID: 21, Status: "success"}},
	}
}

func (s *fakeSite) step(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.events = append(s.events, name)
	if s.onStep != nil {
		s.onStep(name)
	}
	if s.bad[name] {
		return errors.New("private adapter detail")
	}
	return nil
}

func (s *fakeSite) Acquire(ctx context.Context) (Lease, error) {
	if !s.lock.TryLock() {
		return nil, ErrBusy
	}
	if err := s.step(ctx, "acquire"); err != nil {
		s.lock.Unlock()
		return nil, err
	}
	return s, nil
}
func (s *fakeSite) Release() {
	s.events = append(s.events, "release")
	s.lock.Unlock()
}

func (s *fakeSite) Inspect(ctx context.Context) (Inventory, error) {
	return s.inv, s.step(ctx, "inspect")
}

func (s *fakeSite) Select(ctx context.Context, expected, next ReleaseID) error {
	if err := s.step(ctx, "select:"+string(next)); err != nil {
		return err
	}
	if s.inv.Current != expected {
		return errors.New("selection drift")
	}
	if _, ok := s.inv.Present[next]; !ok {
		return errors.New("missing")
	}
	s.inv.Current = next
	return nil
}

func (s *fakeSite) Probe(ctx context.Context, id ReleaseID) (bool, error) {
	if err := s.step(ctx, "probe:"+string(id)); err != nil {
		return false, err
	}
	if s.inv.Current != id {
		return false, errors.New("changed")
	}
	return !s.unhealthy[id], nil
}

func (s *fakeSite) Begin(ctx context.Context, p Plan) (int64, error) {
	if err := s.step(ctx, "begin:"+string(p.Operation)); err != nil {
		return 0, err
	}
	id := s.next
	s.next++
	s.attempts = append([]fakeAttempt{{ID: id, Trigger: p.Trigger, Operation: p.Operation, Status: "running"}}, s.attempts...)
	return id, nil
}

func (s *fakeSite) InsertLegacy(ctx context.Context, id ReleaseID) error {
	if err := s.step(ctx, "insert:"+string(id)); err != nil {
		return err
	}
	if s.inv.Present[id] != NoRow {
		return errors.New("prior row")
	}
	s.inv.Present[id] = Built
	return nil
}

func (s *fakeSite) MarkActive(ctx context.Context, id ReleaseID) error {
	if err := s.step(ctx, "active:"+string(id)); err != nil {
		return err
	}
	if s.inv.Present[id] == NoRow || s.inv.Current != id {
		return errors.New("bad activation")
	}
	for old, status := range s.inv.Present {
		if status == Active {
			s.inv.Present[old] = Superseded
		}
	}
	s.inv.Present[id] = Active
	return nil
}

func (s *fakeSite) SetStatus(ctx context.Context, id ReleaseID, state ReleaseStatus) error {
	if err := s.step(ctx, string(state)+":"+string(id)); err != nil {
		return err
	}
	if s.inv.Present[id] != NoRow {
		s.inv.Present[id] = state
	}
	return nil
}

func (s *fakeSite) PauseAfterRollback(ctx context.Context) error { return s.step(ctx, "pause") }
func (s *fakeSite) MarkPreviousSuccess(ctx context.Context, exclude int64) error {
	if err := s.step(ctx, "history:rolled_back"); err != nil {
		return err
	}
	for i, row := range s.attempts {
		if row.ID != exclude && row.Status == "success" {
			s.attempts[i].Status = "rolled_back"
			break
		}
	}
	return nil
}

func (s *fakeSite) Finish(ctx context.Context, id int64, o Outcome) error {
	s.finished++
	status := "failed"
	if o.Success {
		status = "success"
	}
	if err := s.step(ctx, "finish:"+status); err != nil {
		return err
	}
	if id <= 0 || s.attempts[0].ID != id || s.attempts[0].Status != "running" {
		return errors.New("stale recorder")
	}
	s.attempts[0].Status = status
	s.attempts[0].Cancelled = o.Cancelled
	return nil
}
