// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64) && cgo

package deliveryworker

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

type barrierTestSession struct {
	mu              sync.Mutex
	job             jobqueue.Job
	started, finish chan struct{}
	runs            int
}

func (s *barrierTestSession) Submit(_ context.Context, id string, r release.StageReceipt, a staticjobs.Admission) (jobqueue.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.job = jobqueue.Job{Request: jobqueue.Request{ID: id, Type: jobqueue.Deploy, Domain: a.Domain, ReleaseID: r.ID}, Status: jobqueue.Pending, Owner: a.Owner}
	return s.job, nil
}
func (s *barrierTestSession) Get(_ context.Context, id string) (jobqueue.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job.ID != id {
		return jobqueue.Job{}, jobqueue.ErrUnknown
	}
	return s.job, nil
}
func (s *barrierTestSession) Cancel(_ context.Context, id string) (jobqueue.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job.ID != id {
		return jobqueue.Job{}, jobqueue.ErrUnknown
	}
	switch s.job.Status {
	case jobqueue.Pending:
		s.job.Status = jobqueue.Cancelled
	case jobqueue.Running:
		s.job.CancelRequested = true
	default:
		return jobqueue.Job{}, jobqueue.ErrTransition
	}
	return s.job, nil
}
func (s *barrierTestSession) Run(ctx context.Context, a staticjobs.Approval) (staticjobs.Outcome, error) {
	s.mu.Lock()
	if a.Request != s.job.Request || s.job.Status != jobqueue.Pending || !a.Approved || a.Owner != s.job.Owner {
		s.mu.Unlock()
		return staticjobs.Outcome{}, staticjobs.ErrApproval
	}
	s.runs++
	s.job.Status = jobqueue.Running
	s.mu.Unlock()
	close(s.started)
	select {
	case <-s.finish:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.job.Status = jobqueue.Cancelled
	return staticjobs.Outcome{Job: s.job}, staticjobs.ErrCancelled
}
func (s *barrierTestSession) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs
}
func newActorTest() (*engine, *barrierTestSession) {
	s := &barrierTestSession{started: make(chan struct{}), finish: make(chan struct{})}
	e := &engine{session: s, owner: jobqueue.Owner{ProjectID: 1, EnvironmentID: 2}, domain: "fixture.test", phase: "ready",
		stage: release.StageReceipt{ID: "20261214-130000-nogit", SHA256: strings.Repeat("a", 64), IndexSHA256: strings.Repeat("b", 64)}}
	return e, s
}
func scopedTestApproval(e *engine, seq uint64) command {
	empty := ""
	return command{Seq: seq, Op: "approve", Job: "abc00001", Stage: e.stage.ID, Expect: &empty, Tree: e.stage.SHA256, Index: e.stage.IndexSHA256}
}

func TestDeliveryApprovalAckLossNeverDispatches(t *testing.T) {
	e, s := newActorTest()
	requests := make(chan inbound, 2)
	requests <- inbound{command: command{Seq: 1, Op: "submit", Job: "abc00001"}}
	requests <- inbound{command: scopedTestApproval(e, 2)}
	close(requests)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n := 0
	closed, err := e.serve(ctx, requests, func(r receipt) error {
		n++
		if r.Op == "approve" {
			return io.ErrClosedPipe
		}
		return nil
	})
	j, readErr := s.Get(ctx, "abc00001")
	if !closed || err != errProtocol || n != 2 || readErr != nil || j.Status != jobqueue.Pending || s.calls() != 0 {
		t.Fatal("lost approval ACK dispatched or retired the wrong job", closed, err, j.Status)
	}
}

func TestDeliveryGetAndCancelStayResponsiveDuringOneRun(t *testing.T) {
	e, s := newActorTest()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	requests := make(chan inbound)
	replies := make(chan receipt)
	type ending struct {
		closed bool
		err    error
	}
	done := make(chan ending, 1)
	go func() {
		closed, err := e.serve(ctx, requests, func(r receipt) error {
			select {
			case replies <- r:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		done <- ending{closed, err}
	}()
	call := func(q command) receipt {
		t.Helper()
		select {
		case requests <- inbound{command: q}:
		case <-ctx.Done():
			t.Fatal("command blocked")
		}
		select {
		case r := <-replies:
			return r
		case <-ctx.Done():
			t.Fatal("reply blocked")
		}
		return receipt{}
	}
	if r := call(command{Seq: 1, Op: "submit", Job: "abc00001"}); r.Result != "queued" || r.State != "pending" {
		t.Fatal("lost durable admission")
	}
	bad := scopedTestApproval(e, 2)
	bad.Tree = strings.Repeat("f", 64)
	if r := call(bad); r.Result != "refused" || s.calls() != 0 {
		t.Fatal("bad pin dispatched")
	}
	if r := call(scopedTestApproval(e, 3)); r.Result != "approved" || r.State != "pending" {
		t.Fatal("right pins not acknowledged")
	}
	select {
	case <-s.started:
	case <-ctx.Done():
		t.Fatal("did not dispatch")
	}
	if r := call(command{Seq: 4, Op: "get", Job: "abc00001"}); r.State != "running" || r.Job != "abc00001" {
		t.Fatal("did not show real job while worker blocked")
	}
	if r := call(command{Seq: 5, Op: "cancel", Job: "abc00001"}); r.Result != "ok" || r.CancelRequested == nil || !*r.CancelRequested {
		t.Fatal("did not forward real pre-barrier cancel")
	}
	if r := call(scopedTestApproval(e, 6)); r.Result != "refused" || s.calls() != 1 {
		t.Fatal("did not fence reapproval")
	}
	close(s.finish)
	close(requests)
	select {
	case end := <-done:
		if !end.closed || end.err != nil {
			t.Fatal("clean EOF did not join claimant", end)
		}
	case <-ctx.Done():
		t.Fatal("EOF did not join")
	}
	j, err := s.Get(context.Background(), "abc00001")
	if err != nil || j.Status != jobqueue.Cancelled || s.calls() != 1 {
		t.Fatal("wrong terminal result after claim cancellation")
	}
}
func TestDeliveryProtocolRefusesSkippedSequenceAndReadonlyMutations(t *testing.T) {
	e, s := newActorTest()
	e.phase = "readonly"
	requests := make(chan inbound, 2)
	requests <- inbound{command: command{Seq: 1, Op: "submit", Job: "abc00001"}}
	requests <- inbound{command: command{Seq: 3, Op: "quit"}}
	close(requests)
	n := 0
	closed, err := e.serve(context.Background(), requests, func(r receipt) error {
		n++
		if r.Result != "refused" || r.Reason != "readonly" {
			t.Fatal("readonly attempted admission")
		}
		return nil
	})
	if !closed || !errors.Is(err, errProtocol) || n != 1 || s.calls() != 0 {
		t.Fatal("sequence or readonly fence failed")
	}
}
