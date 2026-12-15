// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

// TimedSession owns both leases for one synthetic lane. Do not copy it.
// It never constructs a trusted approval from a job or an artifact on disk.
type TimedSession struct {
	life sync.RWMutex // drain calls before releasing either lease
	work sync.Mutex   // serialize artifact work, review and run
	gate sync.Mutex   // short mutations + publication of a fail-closed stop

	f         Fixture
	q         *jobqueue.Queue
	w         *release.PairLease
	recovery  bool
	closed    bool
	uncertain atomic.Bool
	pending   *TimedReview
	observe   func(string) // only same-package synthetic tests
}

// TimedStage is unserved, session-bound content and conveys no approval.
type TimedStage struct {
	session  *TimedSession
	artifact release.StageReceipt
}

func (r TimedStage) Artifact() release.StageReceipt { return r.artifact }

// TimedIntent is a display copy of the exact reviewed transition. Include
// the current artifact's pins as well as the candidate's, not just the IDs.
type TimedIntent struct {
	ReviewID                string // unique even when the fixture clock and policy revision repeat
	Owner                   jobqueue.Owner
	Request                 jobqueue.Request
	Revision                int64
	Before                  string
	BeforeTree, BeforeIndex string
	TargetTree, TargetIndex string
}

// TimedReview is live, opaque, and tied to the first successful timed
// decision for this exact request and pair. It is not an operator grant.
type TimedReview struct {
	stage  TimedStage
	intent TimedIntent
	guard  jobqueue.TimedReview
}

func (r TimedReview) Intent() TimedIntent { return r.intent }

// TimedAdmission and TimedApproval are separate trusted fixture decisions.
// Neither is authentication or a way to switch the persisted policy lane.
type TimedAdmission struct {
	Approved bool
	Intent   TimedIntent
}
type TimedApproval struct {
	Approved bool
	Intent   TimedIntent
}

func (s *TimedSession) Close() error {
	s.life.Lock()
	defer s.life.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.pending = nil
	s.w.Close()
	return s.q.Close()
}

func (s *TimedSession) ready(ctx context.Context) error {
	if s.closed {
		return jobqueue.ErrClosed
	}
	if s.uncertain.Load() || s.recovery {
		return ErrReconcile
	}
	if ctx == nil {
		return jobqueue.ErrInvalid
	}
	return ctx.Err()
}

// timedLedger prevents another goroutine's fresh mutation from fitting
// between an ambiguous database return and the fail-closed session stop.
// The long filesystem verification and switch are outside this lock.
func timedLedger[T any](ctx context.Context, s *TimedSession, fn func() (T, error)) (T, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	var zero T
	if err := s.ready(ctx); err != nil {
		return zero, err
	}
	if err := s.w.VerifyTimedPair(ctx); err != nil {
		return zero, err
	}
	v, err := fn()
	if errors.Is(err, jobqueue.ErrStore) || errors.Is(err, jobqueue.ErrLab) || errors.Is(err, ErrReconcile) {
		s.uncertain.Store(true)
		return zero, errors.Join(ErrReconcile, err)
	}
	return v, err
}

// PolicyStatus reports durable policy metadata, not permission to deploy.
func (s *TimedSession) PolicyStatus(ctx context.Context) (jobqueue.TimedPolicyStatus, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return jobqueue.TimedPolicyStatus{}, jobqueue.ErrClosed
	}
	if err := s.w.VerifyTimedPair(ctx); err != nil {
		return jobqueue.TimedPolicyStatus{}, err
	}
	return s.q.TimedStatus(ctx)
}

func (s *TimedSession) ChangeFreeze(ctx context.Context, change jobqueue.PolicyChange) (jobqueue.PolicyResult, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	return timedLedger(ctx, s, func() (jobqueue.PolicyResult, error) { return s.q.ChangeFreeze(ctx, change) })
}

func (s *TimedSession) ChangeRollout(ctx context.Context, expected int64, next jobqueue.RolloutState) (jobqueue.RolloutResult, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	return timedLedger(ctx, s, func() (jobqueue.RolloutResult, error) { return s.q.ChangeTimedRollout(ctx, expected, next) })
}

func (s *TimedSession) Get(ctx context.Context, id string) (jobqueue.Job, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return jobqueue.Job{}, jobqueue.ErrClosed
	}
	if err := s.w.VerifyTimedPair(ctx); err != nil {
		return jobqueue.Job{}, err
	}
	j, err := s.q.Get(ctx, id)
	if err != nil {
		return jobqueue.Job{}, err
	}
	if j.Owner != s.f.Owner || j.Domain != s.f.Domain {
		return jobqueue.Job{}, jobqueue.ErrUnknown
	}
	return j, nil
}

func (s *TimedSession) Inspect(ctx context.Context) (release.Proof, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return release.Proof{}, err
	}
	return s.w.Inspect(ctx)
}

func (s *TimedSession) VerifiedIndex(ctx context.Context, id string) ([]byte, release.Proof, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return nil, release.Proof{}, err
	}
	return s.w.VerifiedIndex(ctx, id)
}

func (s *TimedSession) retireCancelled(ctx context.Context) error {
	if s.pending == nil {
		return nil
	}
	i := s.pending.intent
	j, err := s.q.Get(ctx, i.Request.ID)
	if err != nil {
		return err
	}
	if j.Owner != i.Owner || j.Request != i.Request {
		s.uncertain.Store(true)
		return ErrReconcile
	}
	if j.Status != jobqueue.Cancelled {
		return ErrPending
	}
	s.pending = nil
	return nil
}

// Staging accepts only a detached directory in a private unmanaged fixture.
// In particular neither member of the pair nor its ancestors are inputs.
func (s *TimedSession) detached(src release.Source) error {
	for _, root := range []string{s.f.Ledger, s.f.Workspace.Root} {
		for _, pair := range [][2]string{{root, src.Dir}, {src.Dir, root}} {
			rel, err := filepath.Rel(pair[0], pair[1])
			if err != nil || rel != ".." && !strings.HasPrefix(rel, "../") {
				return ErrFixture
			}
		}
	}
	parent, err := protectedpath.OpenPinnedParent(src.Dir, s.f.timedParent)
	if err != nil {
		return ErrFixture
	}
	defer parent.Close()
	pinned := fmt.Sprintf("/proc/self/fd/%d/%s", parent.Fd(), filepath.Base(src.Dir))
	info, err := os.Lstat(pinned)
	if err != nil || !info.IsDir() {
		return ErrFixture
	}
	return nil
}

// Stage copies inert sample bytes; it neither checks for permission to
// select them nor selects them. The timed review begins only in Review.
func (s *TimedSession) Stage(ctx context.Context, src release.Source) (TimedStage, error) {
	return s.stage(ctx, src, "", "")
}

// StagePinned compares detached sample digests to the plan before writing
// any staged artifact. StageReviewed independently verifies the pinned copy.
func (s *TimedSession) StagePinned(ctx context.Context, src release.Source, tree, index string) (TimedStage, error) {
	if tree == "" || index == "" {
		return TimedStage{}, release.ErrPin
	}
	return s.stage(ctx, src, tree, index)
}

func (s *TimedSession) stage(ctx context.Context, src release.Source, tree, index string) (TimedStage, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return TimedStage{}, err
	}
	if s.f.timedSalt != "" && (tree == "" || index == "") {
		return TimedStage{}, release.ErrPin
	}
	if err := s.retireCancelled(ctx); err != nil {
		return TimedStage{}, err
	}
	if _, err := timedLedger(ctx, s, func() (jobqueue.TimedPolicyStatus, error) {
		return s.q.TimedStatus(ctx)
	}); err != nil {
		return TimedStage{}, err
	}
	if err := s.detached(src); err != nil {
		return TimedStage{}, err
	}
	p, err := s.w.Plan(ctx, src)
	if err != nil {
		return TimedStage{}, err
	}
	if tree != "" && (p.SHA256 != tree || p.IndexSHA256 != index) {
		return TimedStage{}, release.ErrPin
	}
	stage, err := s.w.StageReviewed(ctx, src, p)
	if err != nil {
		return TimedStage{}, err
	}
	if err := s.ready(ctx); err != nil {
		return TimedStage{}, err
	}
	return TimedStage{session: s, artifact: stage}, nil
}

// Review checks the exact artifact and base while holding the peer lease,
// then samples the guard and returns a receipt for that request and epoch.
func (s *TimedSession) Review(ctx context.Context, id string, stage TimedStage) (TimedReview, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return TimedReview{}, err
	}
	if stage.session != s {
		return TimedReview{}, ErrApproval
	}
	if err := s.retireCancelled(ctx); err != nil {
		return TimedReview{}, err
	}
	policy, err := timedLedger(ctx, s, func() (jobqueue.TimedPolicyStatus, error) {
		return s.q.TimedStatus(ctx)
	})
	if err != nil {
		return TimedReview{}, err
	}
	p, err := s.switchPins(ctx, stage.artifact)
	if err != nil {
		return TimedReview{}, err
	}
	kind := jobqueue.Deploy
	if p.Before != "" {
		kind = jobqueue.Update
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return TimedReview{}, jobqueue.ErrStore
	}
	i := TimedIntent{
		ReviewID: hex.EncodeToString(nonce[:]),
		Owner:    s.f.Owner, Request: jobqueue.Request{ID: id, Type: kind, Domain: s.f.Domain, ReleaseID: p.Target},
		Revision: policy.Manual.Revision, Before: p.Before, BeforeTree: p.BeforeTree, BeforeIndex: p.BeforeIndex,
		TargetTree: p.TargetTree, TargetIndex: p.TargetIndex,
	}
	g, err := timedLedger(ctx, s, func() (jobqueue.TimedReview, error) {
		return s.q.ReviewTimed(ctx, i.Request, i.Revision)
	})
	if err != nil {
		return TimedReview{}, err
	}
	return TimedReview{stage: stage, intent: i, guard: g}, nil
}

func (s *TimedSession) Submit(ctx context.Context, r TimedReview, a TimedAdmission) (jobqueue.Job, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(ctx); err != nil {
		return jobqueue.Job{}, err
	}
	if r.stage.session != s || !a.Approved || a.Intent != r.intent {
		return jobqueue.Job{}, ErrApproval
	}
	if err := s.retireCancelled(ctx); err != nil {
		return jobqueue.Job{}, err
	}
	if _, err := s.verifyReview(ctx, r); err != nil {
		return jobqueue.Job{}, err
	}
	j, err := timedLedger(ctx, s, func() (jobqueue.Job, error) { return s.q.EnqueueTimed(ctx, r.guard) })
	if err != nil {
		return jobqueue.Job{}, err
	}
	if j.Owner != r.intent.Owner || j.Request != r.intent.Request || j.Status != jobqueue.Pending {
		s.uncertain.Store(true)
		return jobqueue.Job{}, ErrReconcile
	}
	s.pending = &r
	return j, nil
}

func (i TimedIntent) transition() release.PairSwitch {
	return release.PairSwitch{
		Before: i.Before, BeforeTree: i.BeforeTree, BeforeIndex: i.BeforeIndex,
		Target: i.Request.ReleaseID, TargetTree: i.TargetTree, TargetIndex: i.TargetIndex,
	}
}

func (s *TimedSession) switchPins(ctx context.Context, r release.StageReceipt) (release.PairSwitch, error) {
	if err := s.w.VerifyStage(ctx, r); err != nil {
		return release.PairSwitch{}, err
	}
	before, err := s.w.Inspect(ctx)
	if err != nil {
		return release.PairSwitch{}, err
	}
	if before.Current != r.ExpectedCurrent {
		return release.PairSwitch{}, release.ErrSelection
	}
	p := release.PairSwitch{
		Before: before.Current, BeforeTree: before.SHA256, BeforeIndex: before.IndexSHA256,
		Target: r.ID, TargetTree: r.SHA256, TargetIndex: r.IndexSHA256,
	}
	return p, s.w.CheckSwitch(ctx, p)
}

func (s *TimedSession) verifyReview(ctx context.Context, r TimedReview) (release.PairSwitch, error) {
	want := r.intent.transition()
	got, err := s.switchPins(ctx, r.stage.artifact)
	if err != nil {
		return release.PairSwitch{}, err
	}
	if got != want {
		return release.PairSwitch{}, release.ErrSelection
	}
	return want, nil
}
