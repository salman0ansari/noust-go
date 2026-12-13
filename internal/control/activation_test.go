// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestActivationTranscript(t *testing.T) {
	raw, err := os.ReadFile("testdata/activation.json")
	if err != nil {
		t.Fatal(err)
	}
	var script []struct {
		Name          string
		Request       Request
		Unhealthy     bool
		Result        Result
		Steps         []string
		Current       ReleaseID
		First, Second ReleaseStatus
		History       []string
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&script); err != nil || len(script) != 4 {
		t.Fatal(err, len(script))
	}
	s := newSite()
	for _, tc := range script {
		s.events = nil
		s.unhealthy[first] = tc.Unhealthy
		r, err := Run(context.Background(), s, tc.Request)
		var want error
		if tc.Unhealthy {
			want = ErrUnhealthy
		}
		if !errors.Is(err, want) || r != tc.Result || !slices.Equal(s.events, tc.Steps) {
			t.Fatalf("%s: %+v %v %v", tc.Name, r, err, s.events)
		}
		if s.inv.Current != tc.Current || s.inv.Present[first] != tc.First || s.inv.Present[second] != tc.Second {
			t.Fatal(tc.Name, s.inv)
		}
		var statuses []string
		for _, row := range s.attempts {
			statuses = append(statuses, row.Status)
		}
		if !slices.Equal(statuses, tc.History) {
			t.Fatal(tc.Name, statuses)
		}
		if r.Attempt != 0 {
			row := s.attempts[0]
			if row.ID != r.Attempt || row.Trigger != r.Plan.Trigger || row.Operation != r.Plan.Operation || row.Cancelled {
				t.Fatal(tc.Name, row)
			}
		}
	}
}

func TestRefusalsDoNotRecord(t *testing.T) {
	for _, tc := range []struct {
		name  string
		q     Request
		fault string
		want  error
	}{
		{"invalid trigger", Request{Trigger: "other"}, "", ErrRequest},
		{"invalid id", Request{Target: "bad"}, "", ErrRequest},
		{"acquire", Request{}, "acquire", ErrUnavailable},
		{"metadata unavailable", Request{}, "inspect", ErrInventory},
		{"missing release", Request{Target: "20201201-120000-nogit"}, "", ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite()
			s.bad[tc.fault] = true
			r, err := Run(context.Background(), s, tc.q)
			if !errors.Is(err, tc.want) || r.State != Refused || len(s.attempts) != 2 || s.inv.Current != second || !s.lock.TryLock() {
				t.Fatal(r, err, s.events)
			}
			s.lock.Unlock()
			if tc.want == ErrRequest && len(s.events) > 0 {
				t.Fatal("invalid request acquired lease")
			}
		})
	}
	s := newSite()
	s.inv.Deployments = []Deployment{{ID: 99, SchemaChanged: true}}
	r, err := Run(context.Background(), s, Request{})
	var blocked *SchemaChange
	if !errors.As(err, &blocked) || r.State != Refused || !slices.Equal(s.events, []string{"acquire", "inspect", "release"}) {
		t.Fatal(r, err, s.events)
	}
	if blocked.Error() == "" || strings.Contains(blocked.Error(), "99") {
		t.Fatal("schema details must be returned as structured deployment IDs only")
	}
}

// A gate can time out independently of the caller's context. Its private
// cause must not pass the boundary, but compensating the switch must still run.
type interruptedSite struct {
	*fakeSite
	cause error
}

func (s interruptedSite) Acquire(ctx context.Context) (Lease, error) {
	if _, err := s.fakeSite.Acquire(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s interruptedSite) Probe(ctx context.Context, id ReleaseID) (bool, error) {
	if id == first {
		return false, errors.Join(s.cause, errors.New("private gate diagnosis"))
	}
	return s.fakeSite.Probe(ctx, id)
}

func TestInterruptedGate(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		s := interruptedSite{newSite(), cause}
		r, err := Run(context.Background(), s, Request{})
		if err != cause || r.State != Restored || s.inv.Current != second ||
			s.attempts[0].Status != "failed" || !s.attempts[0].Cancelled {
			t.Fatal(r, err, s.events)
		}
	}
}

func TestNoSiteOrMalformedRelease(t *testing.T) {
	if r, err := Run(context.Background(), nil, Request{}); r.State != Refused || err != ErrUnavailable {
		t.Fatal(r, err)
	}
	s := newSite()
	s.inv.Present["bad"] = Superseded
	if r, err := Run(context.Background(), s, Request{}); r.State != Refused || err != ErrInventory {
		t.Fatal(r, err)
	}
}

func TestRecoveryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		previous                 ReleaseID
		negative, fallbackBroken bool
		fault                    string
		want                     error
		state                    State
		current                  ReleaseID
	}{
		{"select refused", second, false, false, "select:" + string(first), ErrPublish, NotPublished, second},
		{"no previous", "", true, false, "", ErrUnhealthy, NeedsInspection, first},
		{"probe raised", second, false, false, "probe:" + string(first), ErrProbe, NeedsInspection, first},
		{"restore refused", second, true, false, "select:" + string(second), ErrRestore, NeedsInspection, first},
		{"fallback raised", second, true, false, "probe:" + string(second), ErrFallback, NeedsInspection, second},
		{"fallback unhealthy", second, true, true, "", ErrFallback, NeedsInspection, second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite()
			s.inv.Current = tc.previous
			s.unhealthy[first] = tc.negative
			s.unhealthy[second] = tc.fallbackBroken
			s.bad[tc.fault] = true
			r, err := Run(context.Background(), s, Request{Target: first})
			if !errors.Is(err, tc.want) || r.State != tc.state || s.inv.Current != tc.current || s.attempts[0].Status != "failed" || s.finished != 1 {
				t.Fatal(r, err, s.inv, s.events)
			}
			if strings.Contains(err.Error(), "private") || (tc.negative != errors.Is(err, ErrUnhealthy)) || (tc.negative != (s.inv.Present[first] == Failed)) {
				t.Fatal("wrong health classification", err, s.inv)
			}
		})
	}
}

func TestCancellationBoundary(t *testing.T) {
	for _, tc := range []struct {
		when     string
		state    State
		current  ReleaseID
		finished int
	}{
		{"before", Refused, second, 0},
		{"acquire", Refused, second, 0},
		{"inspect", Refused, second, 0},
		{"begin:rollback", NotPublished, second, 1},
		{"select:" + string(first), Restored, second, 1},
		{"probe:" + string(first), Restored, second, 1},
		{"active:" + string(first), Applied, first, 1},
		{"finish:success", Applied, first, 1},
	} {
		t.Run(tc.when, func(t *testing.T) {
			s := newSite()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.when == "before" {
				cancel()
			}
			s.onStep = func(name string) {
				if name == tc.when {
					cancel()
				}
			}
			r, err := Run(ctx, s, Request{})
			cancelled := tc.state != Applied
			if r.State != tc.state || s.inv.Current != tc.current || s.finished != tc.finished || errors.Is(err, context.Canceled) != cancelled {
				t.Fatal(r, err, s.events)
			}
			if tc.finished == 1 && (s.attempts[0].Cancelled != cancelled || (s.attempts[0].Status == "failed") != cancelled) {
				t.Fatal(s.attempts)
			}
			if s.inv.Present[first] == Failed {
				t.Fatal("cancellation treated as failed health")
			}
		})
	}
}

func TestRecordingFailureDoesNotChangeSelection(t *testing.T) {
	for _, step := range []string{
		"begin:rollback", "insert:" + string(older), "active:" + string(older), "rolled_back:" + string(second), "pause", "history:rolled_back", "finish:success",
	} {
		t.Run(step, func(t *testing.T) {
			s := newSite()
			s.bad[step] = true
			r, err := Run(context.Background(), s, Request{Target: older})
			if err != nil || r.State != Applied || !r.RecordingIncomplete || s.inv.Current != older || !r.Plan.Legacy {
				t.Fatal(r, err, s.events)
			}
			if (step == "begin:rollback") != (s.finished == 0) {
				t.Fatal(s.events)
			}
		})
	}
	s := newSite()
	s.unhealthy[first] = true
	s.bad["failed:"+string(first)] = true
	r, err := Run(context.Background(), s, Request{})
	if !errors.Is(err, ErrUnhealthy) || r.State != Restored || !r.RecordingIncomplete || s.inv.Current != second {
		t.Fatal(r, err, s.events)
	}
}

func TestNoOverwritingDriftDuringRecovery(t *testing.T) {
	s := newSite()
	s.unhealthy[first] = true
	s.onStep = func(event string) {
		if event == "failed:"+string(first) {
			s.inv.Current = tenth
		}
	}
	r, err := Run(context.Background(), s, Request{})
	if !errors.Is(err, ErrRestore) || !errors.Is(err, ErrUnhealthy) || r.State != NeedsInspection || s.inv.Current != tenth {
		t.Fatal(r, err, s.events)
	}
}

func TestParallelWriterDeniedUntilRecorderCloses(t *testing.T) {
	s := newSite()
	atFinish, proceed := make(chan struct{}), make(chan struct{})
	s.onStep = func(event string) {
		if event == "finish:success" {
			close(atFinish)
			<-proceed
		}
	}
	complete := make(chan error, 1)
	go func() { _, err := Run(context.Background(), s, Request{}); complete <- err }()
	select {
	case <-atFinish:
	case err := <-complete:
		t.Fatalf("missing finish event: %v", err)
	}
	r, err := Run(context.Background(), s, Request{Target: second})
	close(proceed)
	if workerErr := <-complete; workerErr != nil {
		t.Fatal(workerErr)
	}
	if r.State != Refused || !errors.Is(err, ErrBusy) || s.inv.Current != first || s.finished != 1 {
		t.Fatal(r, err, s.events)
	}
	s.onStep = nil
	if r, err = Run(context.Background(), s, Request{Target: second}); err != nil || r.State != Applied {
		t.Fatal(r, err)
	}
}
