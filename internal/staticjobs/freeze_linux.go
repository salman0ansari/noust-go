// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

// FreezeSession is an exclusive, owner-private synthetic deploy/update
// coordinator. It keeps both paired leases for its lifetime and does not
// expose its queue, workspace lease, or a production authorization surface.
type FreezeSession struct {
	life sync.RWMutex // drain calls before closing either lease
	work sync.Mutex   // serialize staging, reviews and release selection
	f    Fixture
	q    *jobqueue.Queue
	w    *release.PairLease

	closed    bool
	uncertain atomic.Bool
	pending   *freezeReview
	observe   func(string) // same-package fixture tests only
}

type freezeReview struct {
	stage FreezeStage
	req   jobqueue.Request
}

// FreezeStage is bound to the live session and the policy revision under
// which its pinned artifact was staged. Its display copy conveys no authority.
type FreezeStage struct {
	session  *FreezeSession
	revision int64
	artifact release.StageReceipt
}

func (r FreezeStage) Artifact() release.StageReceipt { return r.artifact }

func freezeScope(f Fixture) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf(
		"noust/static-pair/v4/freeze\x00%d\x00%d\x00%s", f.Owner.ProjectID, f.Owner.EnvironmentID, f.Domain))))
}

// InitFreeze creates fresh synthetic sibling roots. Neither an existing
// workspace nor an interrupted partial initialization is adopted or repaired.
func InitFreeze(ctx context.Context, f Fixture) error {
	if ctx == nil || ctx.Err() != nil || !protectedFixture(f) {
		return ErrFixture
	}
	qParent, err := protectedpath.OpenParent(f.Ledger)
	if err != nil {
		return ErrFixture
	}
	defer qParent.Close()
	wParent, err := protectedpath.OpenParent(f.Workspace.Root)
	if err != nil {
		return ErrFixture
	}
	defer wParent.Close()
	qfi, qerr := qParent.Stat()
	wfi, werr := wParent.Stat()
	if qerr != nil || werr != nil || !os.SameFile(qfi, wfi) {
		return ErrFixture
	}
	for _, path := range []string{f.Ledger, f.Workspace.Root} {
		checked := fmt.Sprintf("/proc/self/fd/%d/%s", qParent.Fd(), filepath.Base(path))
		if _, err := os.Lstat(checked); !errors.Is(err, os.ErrNotExist) {
			return ErrFixture
		}
	}
	var generation [32]byte
	if _, err := rand.Read(generation[:]); err != nil {
		return ErrFixture
	}
	p := release.Pair{Generation: hex.EncodeToString(generation[:]), Scope: freezeScope(f)}
	p.Workspace, err = f.Workspace.SeedFreezePair(ctx, p)
	if err != nil {
		return err
	}
	q, err := jobqueue.InitFreezePaired(ctx, f.Ledger, f.Owner, jobqueue.PairIdentity{
		Generation: p.Generation, Workspace: p.Workspace, Domain: f.Domain,
	})
	if err != nil {
		return err
	}
	defer q.Close()
	_, p.Ledger = q.Pair()
	if err := f.Workspace.SealFreezePair(ctx, p); err != nil {
		return err
	}
	l, err := f.Workspace.OpenFreezePair(ctx, p, false)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := l.Clean(ctx); err != nil {
		return err
	}
	state, err := q.FreezeStatus(ctx)
	if err != nil || state != (jobqueue.PolicyState{Revision: 1}) {
		return ErrReconcile
	}
	return nil
}

// OpenFreeze refuses unresolved work. It neither constructs approvals from
// disk nor changes the selected release to recover an interrupted operation.
func OpenFreeze(ctx context.Context, f Fixture) (*FreezeSession, error) {
	return openFreeze(ctx, f, nil)
}

func openFreeze(ctx context.Context, f Fixture, observe func(string)) (*FreezeSession, error) {
	return openFreezeMode(ctx, f, observe, false)
}

// RecoverFreeze only settles existing paired interruption evidence or
// retires orphaned reviews. It never starts or replays an activation.
func RecoverFreeze(ctx context.Context, f Fixture) error {
	s, err := openFreezeMode(ctx, f, nil, true)
	if err != nil {
		return err
	}
	return s.Close()
}

func openFreezeMode(ctx context.Context, f Fixture, observe func(string), recover bool) (*FreezeSession, error) {
	if ctx == nil || ctx.Err() != nil || !protectedFixture(f) {
		return nil, ErrFixture
	}
	q, err := jobqueue.OpenFreezePaired(ctx, f.Ledger, f.Owner, f.Domain)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = q.Close()
		}
	}()
	id, ledger := q.Pair()
	p := release.Pair{Generation: id.Generation, Scope: freezeScope(f), Workspace: id.Workspace, Ledger: ledger}
	l, err := f.Workspace.OpenFreezePair(ctx, p, recover)
	if err != nil {
		return nil, ErrReconcile
	}
	defer func() {
		if !keep {
			l.Close()
		}
	}()
	s := &FreezeSession{f: f, q: q, w: l, observe: observe}
	a, active, err := q.Attempt(ctx)
	if err != nil || active && !recover {
		return nil, ErrReconcile
	}
	if active {
		if _, err := s.resolve(ctx, a, true); err != nil {
			return nil, err
		}
	}
	if err := l.Clean(ctx); err != nil {
		return nil, ErrReconcile
	}
	if recover {
		if err := q.PairedOrphans(ctx); err != nil {
			return nil, ErrReconcile
		}
	} else {
		for _, status := range []jobqueue.Status{jobqueue.Pending, jobqueue.Running} {
			jobs, err := q.List(ctx, jobqueue.Filter{Domain: f.Domain, Status: status, Limit: 1})
			if err != nil || len(jobs) > 0 {
				return nil, ErrReconcile
			}
		}
	}
	keep = true
	return s, nil
}

func (s *FreezeSession) Close() error {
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

func (s *FreezeSession) ready() error {
	if s.closed {
		return jobqueue.ErrClosed
	}
	if s.uncertain.Load() {
		return ErrReconcile
	}
	return nil
}

func (s *FreezeSession) FreezeStatus(ctx context.Context) (jobqueue.PolicyState, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return jobqueue.PolicyState{}, jobqueue.ErrClosed
	}
	if err := s.w.VerifyFreezePair(ctx); err != nil {
		return jobqueue.PolicyState{}, err
	}
	return s.q.FreezeStatus(ctx)
}

func (s *FreezeSession) ChangeFreeze(ctx context.Context, c jobqueue.PolicyChange) (jobqueue.PolicyResult, error) {
	// Deliberately do not acquire work. The ledger can accept a hold
	// during review; its transaction races the activation reservation.
	s.life.RLock()
	defer s.life.RUnlock()
	if err := s.ready(); err != nil {
		return jobqueue.PolicyResult{}, err
	}
	if err := s.w.VerifyFreezePair(ctx); err != nil {
		return jobqueue.PolicyResult{}, err
	}
	p, err := s.q.ChangeFreeze(ctx, c)
	if errors.Is(err, jobqueue.ErrStore) {
		s.uncertain.Store(true)
	}
	return p, err
}

func (s *FreezeSession) Get(ctx context.Context, id string) (jobqueue.Job, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return jobqueue.Job{}, jobqueue.ErrClosed
	}
	if err := s.w.VerifyFreezePair(ctx); err != nil {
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

func (s *FreezeSession) Inspect(ctx context.Context) (release.Proof, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(); err != nil {
		return release.Proof{}, err
	}
	return s.w.Inspect(ctx)
}

func (s *FreezeSession) VerifiedIndex(ctx context.Context, id string) ([]byte, release.Proof, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(); err != nil {
		return nil, release.Proof{}, err
	}
	return s.w.VerifiedIndex(ctx, id)
}

func (s *FreezeSession) retireCancelled(ctx context.Context) error {
	if s.pending == nil {
		return nil
	}
	j, err := s.q.Get(ctx, s.pending.req.ID)
	if err != nil {
		return err
	}
	if j.Status != jobqueue.Cancelled || j.Request != s.pending.req {
		return ErrPending
	}
	s.pending = nil
	return nil
}

func (s *FreezeSession) openRevision(ctx context.Context, expect int64) (int64, error) {
	p, err := s.q.FreezeStatus(ctx)
	if err != nil {
		return 0, err
	}
	if p.Frozen {
		return 0, jobqueue.ErrPolicyFrozen
	}
	if expect > 0 && p.Revision != expect {
		return 0, jobqueue.ErrPolicyStale
	}
	return p.Revision, nil
}

// Only a detached source below a private, unmanaged sample parent may
// enter this fixture. In particular, neither half of the pair is input.
func (s *FreezeSession) checkSource(src release.Source) error {
	for _, root := range []string{s.f.Ledger, s.f.Workspace.Root} {
		for _, paths := range [][2]string{{root, src.Dir}, {src.Dir, root}} {
			rel, err := filepath.Rel(paths[0], paths[1])
			if err != nil || rel != ".." && !strings.HasPrefix(rel, "../") {
				return ErrFixture
			}
		}
	}
	parent, err := protectedpath.OpenParent(src.Dir)
	if err != nil {
		return ErrFixture
	}
	defer parent.Close()
	checked := fmt.Sprintf("/proc/self/fd/%d/%s", parent.Fd(), filepath.Base(src.Dir))
	fi, err := os.Lstat(checked)
	if err != nil || !fi.IsDir() {
		return ErrFixture
	}
	return nil
}

// Stage pins sample artifact bytes without changing the selected release.
// If policy changes during staging, an unselected artifact may remain,
// but no review is returned and the old approval cannot be re-created.
func (s *FreezeSession) Stage(ctx context.Context, src release.Source) (FreezeStage, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(); err != nil {
		return FreezeStage{}, err
	}
	revision, err := s.openRevision(ctx, 0)
	if err != nil {
		return FreezeStage{}, err
	}
	if err := s.retireCancelled(ctx); err != nil {
		return FreezeStage{}, err
	}
	if err := s.checkSource(src); err != nil {
		return FreezeStage{}, err
	}
	pin, err := s.w.Plan(ctx, src)
	if err != nil {
		return FreezeStage{}, err
	}
	staged, err := s.w.StageReviewed(ctx, src, pin)
	if err != nil {
		return FreezeStage{}, err
	}
	if _, err = s.openRevision(ctx, revision); err != nil {
		return FreezeStage{}, err
	}
	return FreezeStage{session: s, revision: revision, artifact: staged}, nil
}

func (s *FreezeSession) Submit(ctx context.Context, id string, stage FreezeStage, admission Admission) (jobqueue.Job, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(); err != nil {
		return jobqueue.Job{}, err
	}
	if !admission.Approved || admission.Owner != s.f.Owner || admission.Domain != s.f.Domain ||
		stage.session != s || stage.revision < 1 {
		return jobqueue.Job{}, ErrApproval
	}
	if _, err := s.openRevision(ctx, stage.revision); err != nil {
		return jobqueue.Job{}, err
	}
	if err := s.retireCancelled(ctx); err != nil {
		return jobqueue.Job{}, err
	}
	kind := jobqueue.Deploy
	if stage.artifact.ExpectedCurrent != "" {
		kind = jobqueue.Update
	}
	r := freezeReview{stage: stage, req: jobqueue.Request{ID: id, Type: kind, Domain: s.f.Domain, ReleaseID: stage.artifact.ID}}
	if _, err := s.checkSwitch(ctx, r); err != nil {
		return jobqueue.Job{}, err
	}
	j, err := s.q.EnqueueReviewed(ctx, r.req, stage.revision)
	if err != nil {
		if errors.Is(err, jobqueue.ErrStore) {
			s.uncertain.Store(true)
		}
		return jobqueue.Job{}, err
	}
	s.pending = &r
	return j, nil
}

func (s *FreezeSession) checkSwitch(ctx context.Context, r freezeReview) (release.PairSwitch, error) {
	stage := r.stage.artifact
	if err := s.w.VerifyStage(ctx, stage); err != nil {
		return release.PairSwitch{}, err
	}
	old, err := s.w.Inspect(ctx)
	if err != nil {
		return release.PairSwitch{}, err
	}
	if old.Current != stage.ExpectedCurrent {
		return release.PairSwitch{}, release.ErrSelection
	}
	p := release.PairSwitch{
		Before: stage.ExpectedCurrent, BeforeTree: old.SHA256, BeforeIndex: old.IndexSHA256,
		Target: stage.ID, TargetTree: stage.SHA256, TargetIndex: stage.IndexSHA256,
	}
	return p, s.w.CheckSwitch(ctx, p)
}

func (s *FreezeSession) seen(name string) {
	if s.observe != nil {
		s.observe(name)
	}
}

func (s *FreezeSession) Run(ctx context.Context, a Approval) (Outcome, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.work.Lock()
	defer s.work.Unlock()
	if err := s.ready(); err != nil {
		return Outcome{}, err
	}
	if s.pending == nil {
		return Outcome{}, jobqueue.ErrIdle
	}
	r := *s.pending
	stage := r.stage.artifact
	if !a.Approved || a.Owner != s.f.Owner || a.Request != r.req ||
		a.ExpectedCurrent != stage.ExpectedCurrent || a.SHA256 != stage.SHA256 {
		return Outcome{}, ErrApproval
	}
	if err := s.w.VerifyFreezePair(ctx); err != nil {
		return Outcome{}, err
	}
	claim, err := s.q.ClaimReviewed(ctx, r.stage.revision)
	if err != nil {
		if errors.Is(err, jobqueue.ErrStore) {
			s.uncertain.Store(true)
			return Outcome{}, ErrReconcile
		}
		if j, lookup := s.q.Get(ctx, r.req.ID); lookup == nil && j.Request == r.req && j.Status == jobqueue.Cancelled {
			s.pending = nil
			return Outcome{Job: j}, ErrCancelled
		}
		return Outcome{}, err
	}
	s.pending = nil
	if claim.Job.Request != r.req || claim.Job.Owner != s.f.Owner {
		s.uncertain.Store(true)
		return Outcome{}, ErrReconcile
	}
	s.seen("claimed")
	p, err := s.checkSwitch(ctx, r)
	if err != nil {
		return s.finishBeforeBarrier(ctx, claim, err)
	}
	slot, err := s.q.BeginPairedReviewed(ctx, claim, r.req, jobqueue.SwitchPins{
		Before: p.Before, BeforeTree: p.BeforeTree, BeforeIndex: p.BeforeIndex,
		TargetTree: p.TargetTree, TargetIndex: p.TargetIndex,
	}, r.stage.revision)
	if err != nil {
		if errors.Is(err, jobqueue.ErrTransition) || errors.Is(err, jobqueue.ErrPolicyFrozen) ||
			errors.Is(err, jobqueue.ErrPolicyStale) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			j, getErr := s.q.Get(done, r.req.ID)
			_, active, readErr := s.q.Attempt(done)
			if getErr == nil && readErr == nil && !active && j.Request == r.req &&
				j.Status == jobqueue.Running && !j.Activating && (j.CancelRequested || ctx.Err() != nil) {
				return s.finishBeforeBarrier(ctx, claim, err)
			}
		}
		s.uncertain.Store(true)
		return Outcome{}, ErrReconcile
	}

	s.seen("barrier")
	p.Binding = slot.Tag
	proof, err := s.w.Switch(ctx, p, s.observe)
	if err != nil {
		s.uncertain.Store(true)
		return Outcome{}, ErrReconcile
	}
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	out, err := s.resolve(done, slot, false)
	if err != nil || out.Job.Status != jobqueue.Completed || out.Proof != proof {
		s.uncertain.Store(true)
		return Outcome{Job: out.Job, Proof: proof}, ErrReconcile
	}
	return out, nil
}

func (s *FreezeSession) finishBeforeBarrier(ctx context.Context, claim jobqueue.Claim, cause error) (Outcome, error) {
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		if _, err := s.q.Cancel(done, claim.Job.ID); errors.Is(err, jobqueue.ErrStore) {
			s.uncertain.Store(true)
			return Outcome{}, errors.Join(ErrReconcile, cause)
		}
	}
	// Finish observes cancellation and picks the terminal result in the
	// same transaction. A concurrent hold can't be overwritten by failure.
	j, err := s.q.Finish(done, claim, jobqueue.Failed)
	if err != nil {
		s.uncertain.Store(true)
		return Outcome{}, errors.Join(ErrReconcile, cause)
	}
	if j.Status == jobqueue.Cancelled {
		return Outcome{Job: j}, errors.Join(ErrCancelled, cause)
	}
	return Outcome{Job: j}, cause
}

func (s *FreezeSession) resolve(ctx context.Context, a jobqueue.PairedAttempt, restarted bool) (Outcome, error) {
	p := release.PairSwitch{
		Binding: a.Tag, Before: a.Pins.Before, BeforeTree: a.Pins.BeforeTree, BeforeIndex: a.Pins.BeforeIndex,
		Target: a.Request.ReleaseID, TargetTree: a.Pins.TargetTree, TargetIndex: a.Pins.TargetIndex,
	}
	var terminal string
	if a.Verdict != jobqueue.Running {
		terminal = string(a.Verdict)
	}
	outcome, proof, err := s.w.Reconcile(ctx, p, terminal)
	if err != nil {
		return Outcome{}, ErrReconcile
	}
	verdict := jobqueue.Status(outcome)
	if !restarted && verdict != jobqueue.Completed {
		return Outcome{}, ErrReconcile
	}
	j, err := s.q.SettlePaired(ctx, a, verdict, restarted && verdict == jobqueue.Failed)
	if err != nil {
		return Outcome{Proof: proof}, ErrReconcile
	}
	s.seen("terminal")
	if err := s.w.Ack(ctx, p, outcome); err != nil {
		return Outcome{Job: j, Proof: proof}, ErrReconcile
	}
	s.seen("acked")
	if err := s.q.ClearPaired(ctx, a, verdict); err != nil {
		return Outcome{Job: j, Proof: proof}, ErrReconcile
	}
	return Outcome{Job: j, Proof: proof}, nil
}
