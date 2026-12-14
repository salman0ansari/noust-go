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
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

func canPair(f Fixture) bool {
	return f.Owner.ProjectID > 0 && f.Owner.EnvironmentID > 0 && len(f.Domain) <= 253 && testDomain.MatchString(f.Domain) &&
		f.Ledger != f.Workspace.Root && filepath.IsAbs(f.Ledger) && filepath.IsAbs(f.Workspace.Root) &&
		filepath.Clean(f.Ledger) == f.Ledger && filepath.Clean(f.Workspace.Root) == f.Workspace.Root &&
		filepath.Dir(f.Ledger) == filepath.Dir(f.Workspace.Root)
}

func scope(f Fixture) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("noust/static-pair/v2\x00%d\x00%d\x00%s",
		f.Owner.ProjectID, f.Owner.EnvironmentID, f.Domain))))
}

// InitPaired creates two new, private synthetic sibling roots. No existing
// queue or release format can be adopted. A partial init is not a pair.
func InitPaired(ctx context.Context, f Fixture) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !canPair(f) {
		return ErrFixture
	}
	for _, p := range []string{f.Ledger, f.Workspace.Root} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return ErrFixture
		}
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return ErrFixture
	}
	p := release.Pair{Generation: hex.EncodeToString(random[:]), Scope: scope(f)}
	ws, err := f.Workspace.SeedPair(ctx, p)
	if err != nil {
		return err
	}
	q, err := jobqueue.InitPaired(ctx, f.Ledger, f.Owner, jobqueue.PairIdentity{
		Generation: p.Generation, Workspace: ws, Domain: f.Domain,
	})
	if err != nil {
		return err
	}
	defer q.Close()
	_, p.Ledger = q.Pair()
	p.Workspace = ws
	return f.Workspace.SealPair(ctx, p)
}

// OpenPaired takes the ledger lease first, resolves only evidence for the
// exact paired queue/workspace, and never reruns a claimed job.
func OpenPaired(ctx context.Context, f Fixture) (*Session, error) { return openPaired(ctx, f, nil) }
func openPaired(ctx context.Context, f Fixture, observer func(string)) (*Session, error) {
	return openPairedMode(ctx, f, observer, true)
}

// OpenPairedClean verifies the existing pair and refuses unresolved work.
// Unlike explicit recovery it never settles an orphan or switches a release.
func OpenPairedClean(ctx context.Context, f Fixture) (*Session, error) {
	return openPairedMode(ctx, f, nil, false)
}

func openPairedMode(ctx context.Context, f Fixture, observer func(string), reconcile bool) (*Session, error) {
	if !canPair(f) {
		return nil, ErrFixture
	}
	q, err := jobqueue.OpenPaired(ctx, f.Ledger, f.Owner, f.Domain)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = q.Close()
		}
	}()
	id, ledger := q.Pair()
	p := release.Pair{Generation: id.Generation, Scope: scope(f), Workspace: id.Workspace, Ledger: ledger}
	s := &Session{fixture: f, queue: q, paired: &p, seen: make(map[string]bool), succeeded: make(map[string]release.Proof), observePaired: observer}
	l, err := f.Workspace.OpenPair(ctx, p, reconcile)
	if err != nil {
		return nil, ErrReconcile
	}
	defer l.Close()
	a, active, err := q.Attempt(ctx)
	if err != nil {
		return nil, ErrReconcile
	}
	if active {
		if !reconcile {
			return nil, ErrReconcile
		}
		if _, err := s.resolvePaired(ctx, l, a, true); err != nil {
			return nil, err
		}
	}
	if err := l.Clean(ctx); err != nil {
		return nil, ErrReconcile
	}
	if reconcile {
		if err := q.PairedOrphans(ctx); err != nil {
			return nil, ErrReconcile
		}
	} else {
		for _, status := range []jobqueue.Status{jobqueue.Pending, jobqueue.Running} {
			jobs, err := q.List(ctx, jobqueue.Filter{Domain: f.Domain, Status: status, Limit: 1})
			if err != nil || len(jobs) != 0 {
				return nil, ErrReconcile
			}
		}
	}
	ready = true
	return s, nil
}

func (s *Session) pairedLease(ctx context.Context) (*release.PairLease, error) {
	if s.stopped != nil {
		return nil, s.stopped
	}
	if s.paired == nil {
		return nil, ErrFixture
	}
	return s.fixture.Workspace.OpenPair(ctx, *s.paired, false)
}

// Plan, StageReviewed and verified local reads are pairing-aware. Do not
// open a paired workspace through the standalone release CLI or APIs.
func (s *Session) Plan(ctx context.Context, src release.Source) (release.Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.pairedLease(ctx)
	if err != nil {
		return release.Pin{}, err
	}
	defer l.Close()
	return l.Plan(ctx, src)
}
func (s *Session) StageReviewed(ctx context.Context, src release.Source, pin release.Pin) (release.StageReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.pairedLease(ctx)
	if err != nil {
		return release.StageReceipt{}, err
	}
	defer l.Close()
	return l.StageReviewed(ctx, src, pin)
}
func (s *Session) Inspect(ctx context.Context) (release.Proof, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.pairedLease(ctx)
	if err != nil {
		return release.Proof{}, err
	}
	defer l.Close()
	return l.Inspect(ctx)
}
func (s *Session) VerifiedIndex(ctx context.Context, id string) ([]byte, release.Proof, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.pairedLease(ctx)
	if err != nil {
		return nil, release.Proof{}, err
	}
	defer l.Close()
	return l.VerifiedIndex(ctx, id)
}

func (s *Session) verifyPairedReview(ctx context.Context, l *release.PairLease, r review) (release.PairSwitch, error) {
	if r.request.Type != jobqueue.Rollback {
		if err := l.VerifyStage(ctx, r.stage); err != nil {
			return release.PairSwitch{}, err
		}
	}
	old, err := l.Inspect(ctx)
	if err != nil {
		return release.PairSwitch{}, err
	}
	if old.Current != r.expected {
		return release.PairSwitch{}, release.ErrSelection
	}
	rollback := r.request.Type == jobqueue.Rollback
	if rollback {
		approved, ok := s.succeeded[r.expected]
		if !ok || approved.SHA256 != old.SHA256 || approved.IndexSHA256 != old.IndexSHA256 {
			return release.PairSwitch{}, release.ErrSelection
		}
	}
	p := release.PairSwitch{
		Before: r.expected, BeforeTree: old.SHA256, BeforeIndex: old.IndexSHA256,
		Target: r.request.ReleaseID, TargetTree: r.digest, TargetIndex: r.index, TargetServed: rollback,
	}
	return p, l.CheckSwitch(ctx, p)
}

func (s *Session) observe(name string) {
	if s.observePaired != nil {
		s.observePaired(name)
	}
}

func (s *Session) activatePaired(ctx context.Context, t attempt) (Outcome, error) {
	l, err := s.pairedLease(ctx)
	if err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	defer l.Close()
	p, err := s.verifyPairedReview(ctx, l, t.review)
	if err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	if err := ctx.Err(); err != nil {
		return s.finish(ctx, t, release.Proof{}, err)
	}
	a, err := s.queue.BeginPaired(ctx, t.claim, t.request, jobqueue.SwitchPins{
		Before: p.Before, BeforeTree: p.BeforeTree, BeforeIndex: p.BeforeIndex,
		TargetTree: p.TargetTree, TargetIndex: p.TargetIndex, TargetServed: p.TargetServed,
	})
	if err != nil {
		// transact signals context cancellation before Commit only. Other
		// commit errors do not prove a missing slot. Recheck the exact
		// unactivated row and absence of any attempt before settling a
		// known pre-barrier cancellation with the original context.
		if errors.Is(err, jobqueue.ErrTransition) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if j, e := s.Get(done, t.request.ID); e == nil && j.Request == t.request &&
				j.Status == jobqueue.Running && !j.Activating && (j.CancelRequested || ctx.Err() != nil) {
				if _, active, e := s.queue.Attempt(done); e == nil && !active {
					return s.finish(ctx, t, release.Proof{}, err)
				}
			}
		}
		s.stopped = ErrReconcile
		return Outcome{}, ErrReconcile
	}
	s.observe("barrier")
	p.Binding = a.Tag
	proof, err := l.Switch(ctx, p, s.observePaired)
	if err != nil {
		s.stopped = ErrReconcile
		return Outcome{}, ErrReconcile
	}
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	out, err := s.resolvePaired(done, l, a, false)
	if err != nil {
		s.stopped = ErrReconcile
		return Outcome{Proof: proof}, err
	}
	if out.Job.Status != jobqueue.Completed || out.Proof != proof {
		s.stopped = ErrReconcile
		return Outcome{}, ErrReconcile
	}
	s.succeeded[proof.Current] = proof
	return out, nil
}

func (s *Session) resolvePaired(ctx context.Context, l *release.PairLease, a jobqueue.PairedAttempt, restarted bool) (Outcome, error) {
	p := release.PairSwitch{
		Binding: a.Tag, Before: a.Pins.Before, BeforeTree: a.Pins.BeforeTree, BeforeIndex: a.Pins.BeforeIndex,
		Target: a.Request.ReleaseID, TargetTree: a.Pins.TargetTree, TargetIndex: a.Pins.TargetIndex, TargetServed: a.Pins.TargetServed,
	}
	var terminal string
	if a.Verdict != jobqueue.Running {
		terminal = string(a.Verdict)
	}
	outcome, proof, err := l.Reconcile(ctx, p, terminal)
	if err != nil {
		return Outcome{}, ErrReconcile
	}
	verdict := jobqueue.Status(outcome)
	// Live success must not clean a prepared or absent frame as failure.
	if !restarted && verdict != jobqueue.Completed {
		return Outcome{}, ErrReconcile
	}
	job, err := s.queue.SettlePaired(ctx, a, verdict, restarted && verdict == jobqueue.Failed)
	if err != nil {
		return Outcome{Proof: proof}, ErrReconcile
	}
	s.observe("terminal")
	if err := l.Ack(ctx, p, outcome); err != nil {
		return Outcome{Job: job, Proof: proof}, ErrReconcile
	}
	s.observe("acked")
	if err := s.queue.ClearPaired(ctx, a, verdict); err != nil {
		return Outcome{Job: job, Proof: proof}, ErrReconcile
	}
	return Outcome{Job: job, Proof: proof}, nil
}
