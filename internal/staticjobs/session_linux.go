// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

// Package staticjobs coordinates one reviewed, synthetic static release at
// a time. It does not authorize callers, accept web input or run workers.
package staticjobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/salman0ansari/noust-go/internal/control"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

var (
	ErrFixture   = errors.New("expected one private static fixture and its existing sibling ledger")
	ErrApproval  = errors.New("missing or mismatched static operator decision")
	ErrPending   = errors.New("another static job is outstanding")
	ErrCancelled = errors.New("static job cancelled before activation")
	ErrReconcile = errors.New("static outcome uncertain; close the session and inspect both stores")
)

// Fixture is trusted local configuration for an already authorized, single
// synthetic domain. Never derive paths, owner or domain from job contents.
type Fixture struct {
	Ledger      string
	Workspace   release.PrivateWorkspace
	Owner       jobqueue.Owner
	Domain      string
	timedParent protectedpath.ParentPin
	timedSalt   string
}

// Admission and Approval model two distinct decisions from a trusted test
// operator. Neither is a login, access token, or serialized job payload.
type Admission struct {
	Approved bool
	Owner    jobqueue.Owner
	Domain   string
}

type Approval struct {
	Approved                bool
	Owner                   jobqueue.Owner
	Request                 jobqueue.Request
	ExpectedCurrent, SHA256 string
}

// Outcome reports committed facts, not predictions. On ErrReconcile a
// nonempty Proof can coexist with no confirmed terminal Job.
type Outcome struct {
	Job   jobqueue.Job
	Proof release.Proof
}

type review struct {
	request                 jobqueue.Request
	expected, digest, index string
	stage                   release.StageReceipt // never written to the ledger
}

// Session exclusively owns the queue. Do not copy it. At most one
// unclaimed review is retained; a new process cannot reconstruct it.
type Session struct {
	mu            sync.Mutex // serialize submit, run and close; Cancel and Get remain available
	fixture       Fixture
	root          os.FileInfo
	queue         *jobqueue.Queue
	pending       *review
	seen          map[string]bool
	succeeded     map[string]release.Proof
	stopped       error
	paired        *release.Pair
	observePaired func(string) // per-session same-package test observer only
}

var testDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)

// Open resumes a previously initialized dedicated ledger. As in jobqueue.Open,
// recovery marks unfinished records failed and interrupted. No job is run.
func Open(ctx context.Context, f Fixture) (*Session, error) {
	if len(f.Domain) > 253 || !testDomain.MatchString(f.Domain) ||
		f.Ledger == f.Workspace.Root || filepath.Dir(f.Ledger) != filepath.Dir(f.Workspace.Root) {
		return nil, ErrFixture
	}
	if _, err := f.Workspace.Inspect(ctx); err != nil {
		return nil, err
	}
	root, err := os.Lstat(f.Workspace.Root)
	if err != nil || !root.IsDir() {
		return nil, ErrFixture
	}
	q, err := jobqueue.Open(ctx, f.Ledger, f.Owner)
	if err != nil {
		return nil, err
	}
	return &Session{fixture: f, root: root, queue: q, seen: make(map[string]bool), succeeded: make(map[string]release.Proof)}, nil
}

// Close forgets every review and approval. It does not replay or complete
// orphaned work. Wait for Run to return before releasing the ledger lock.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	clear(s.succeeded)
	clear(s.seen)
	s.stopped = jobqueue.ErrClosed
	return s.queue.Close()
}

func (s *Session) Get(ctx context.Context, id string) (jobqueue.Job, error) {
	j, err := s.queue.Get(ctx, id)
	if err != nil {
		return jobqueue.Job{}, err
	}
	if j.Owner != s.fixture.Owner || j.Domain != s.fixture.Domain {
		return jobqueue.Job{}, jobqueue.ErrUnknown
	}
	return j, nil
}

// Cancel races the queue's atomic BeginActivation, not the session mutex.
func (s *Session) Cancel(ctx context.Context, id string) (jobqueue.Job, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return jobqueue.Job{}, err
	}
	return s.queue.Cancel(ctx, id)
}

func (s *Session) admit(ctx context.Context, id string, a Admission) error {
	if s.stopped != nil {
		return s.stopped
	}
	if !a.Approved || a.Owner != s.fixture.Owner || a.Domain != s.fixture.Domain {
		return ErrApproval
	}
	if _, err := s.queue.Get(ctx, id); err == nil {
		return jobqueue.ErrDuplicate
	} else if err != jobqueue.ErrUnknown {
		return err
	}
	if s.pending != nil {
		j, err := s.Get(ctx, s.pending.request.ID)
		if err != nil {
			return err
		}
		if j.Status != jobqueue.Cancelled {
			return ErrPending
		}
		s.pending = nil
	}
	return nil
}

func (s *Session) enqueue(ctx context.Context, r review) (jobqueue.Job, error) {
	if err := s.verify(ctx, r); err != nil {
		return jobqueue.Job{}, err
	}
	job, err := s.queue.Enqueue(ctx, r.request)
	if err != nil {
		return jobqueue.Job{}, err
	}
	s.pending = &r
	if job.Type != jobqueue.Rollback {
		s.seen[job.ReleaseID] = true
	}
	return job, nil
}

// Submit accepts a real receipt from StageReviewed, never a forecast or
// source path. Deploy is only the first selection; updates name their base.
func (s *Session) Submit(ctx context.Context, id string, stage release.StageReceipt, a Admission) (jobqueue.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admit(ctx, id, a); err != nil {
		return jobqueue.Job{}, err
	}
	if s.seen[stage.ID] {
		return jobqueue.Job{}, jobqueue.ErrDuplicate
	}
	kind := jobqueue.Deploy
	if stage.ExpectedCurrent != "" {
		kind = jobqueue.Update
	}
	req := jobqueue.Request{ID: id, Type: kind, Domain: s.fixture.Domain, ReleaseID: stage.ID}
	return s.enqueue(ctx, review{request: req, expected: stage.ExpectedCurrent, digest: stage.SHA256, index: stage.IndexSHA256, stage: stage})
}

// SubmitRollback requires both successful selections in this session and
// pins the exact prior proof. A ledger row alone is not a success receipt.
func (s *Session) SubmitRollback(ctx context.Context, id, expectedCurrent, target string, a Admission) (jobqueue.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admit(ctx, id, a); err != nil {
		return jobqueue.Job{}, err
	}
	base, known := s.succeeded[expectedCurrent]
	prior, ok := s.succeeded[target]
	if !known || !ok {
		return jobqueue.Job{}, release.ErrSelection
	}
	inv := control.Inventory{Current: control.ReleaseID(base.Current), Present: map[control.ReleaseID]control.ReleaseStatus{
		control.ReleaseID(base.Current): control.Active, control.ReleaseID(prior.Current): control.Superseded,
	}}
	plan, err := control.Decide(inv, control.Request{Target: control.ReleaseID(target)})
	if err != nil || plan.Operation != control.Rollback {
		return jobqueue.Job{}, release.ErrSelection
	}
	req := jobqueue.Request{ID: id, Type: jobqueue.Rollback, Domain: s.fixture.Domain, ReleaseID: target}
	return s.enqueue(ctx, review{request: req, expected: expectedCurrent, digest: prior.SHA256, index: prior.IndexSHA256})
}

func (s *Session) verify(ctx context.Context, r review) error {
	if s.paired != nil {
		l, err := s.pairedLease(ctx)
		if err != nil {
			return err
		}
		defer l.Close()
		_, err = s.verifyPairedReview(ctx, l, r)
		return err
	}

	root, err := os.Lstat(s.fixture.Workspace.Root)
	if err != nil || !os.SameFile(root, s.root) {
		return ErrFixture
	}
	w := s.fixture.Workspace
	if r.request.Type != jobqueue.Rollback {
		return w.VerifyStage(ctx, r.stage)
	}
	current, err := w.Inspect(ctx)
	if err != nil {
		return err
	}
	base := s.succeeded[r.expected]
	if current.Current != r.expected || current.SHA256 != base.SHA256 || current.IndexSHA256 != base.IndexSHA256 {
		return release.ErrSelection
	}
	return nil
}
