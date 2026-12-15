// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

// Use the independently pinned artifact bytes, not a digest derived by Stage.
func freezeSource(t *testing.T, parent, name string, a pairedArtifact) release.Source {
	t.Helper()
	src := release.Source{Dir: filepath.Join(parent, "source-"+name), Commit: a.Commit}
	for key, body := range a.Files {
		path := filepath.Join(src.Dir, filepath.FromSlash(key))
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, body, 0600))
	}
	return src
}

func freezeAdmission(f Fixture) Admission {
	return Admission{Approved: true, Owner: f.Owner, Domain: f.Domain}
}

func freezeEnqueue(t *testing.T, s *FreezeSession, f Fixture, id, previous string, a pairedArtifact) Approval {
	t.Helper()
	r, err := s.Stage(bg, freezeSource(t, filepath.Dir(f.Ledger), id, a))
	must(t, err)
	stage := r.Artifact()
	if stage.ID == "" || stage.ExpectedCurrent != previous || stage.SHA256 != a.Tree || stage.IndexSHA256 != a.Index {
		t.Fatal("stage differs from reviewed fixture or selected base")
	}
	job, err := s.Submit(bg, id, r, freezeAdmission(f))
	must(t, err)
	kind := jobqueue.Deploy
	if previous != "" {
		kind = jobqueue.Update
	}
	want := jobqueue.Request{ID: id, Type: kind, Domain: f.Domain, ReleaseID: stage.ID}
	if job.Request != want || job.Owner != f.Owner || job.Status != jobqueue.Pending {
		t.Fatalf("incorrect admission: %+v", job)
	}
	return Approval{Approved: true, Owner: f.Owner, Request: want, ExpectedCurrent: previous, SHA256: a.Tree}
}

func freezeRead(t *testing.T, s *FreezeSession, f Fixture, id string, a pairedArtifact) {
	t.Helper()
	pairedLink(t, f, id)
	proof, err := s.Inspect(bg)
	must(t, err)
	if proof.Current != id || proof.SHA256 != a.Tree || proof.IndexSHA256 != a.Index {
		t.Fatalf("selected artifact differs: %+v", proof)
	}
	body, live, err := s.VerifiedIndex(bg, id)
	must(t, err)
	if live.Current != id || live.SHA256 != a.Tree || live.IndexSHA256 != a.Index || !bytes.Equal(body, a.Files["index.html"]) {
		t.Fatal("private index did not match independently pinned content")
	}
	for name, expected := range a.Files {
		b, err := os.ReadFile(filepath.Join(f.Workspace.Root, "current", filepath.FromSlash(name)))
		must(t, err)
		if !bytes.Equal(b, expected) {
			t.Fatalf("selected content differs at %s", name)
		}
	}
}

func freezeCommit(t *testing.T, s *FreezeSession, f Fixture, approval Approval, a pairedArtifact) jobqueue.Job {
	t.Helper()
	out, err := s.Run(bg, approval)
	must(t, err)
	if out.Job.Status != jobqueue.Completed || out.Job.Request != approval.Request || !out.Proof.Changed ||
		out.Proof.Current != approval.Request.ReleaseID || out.Proof.Previous != approval.ExpectedCurrent {
		t.Fatalf("incomplete selection: %+v", out)
	}
	freezeRead(t, s, f, approval.Request.ReleaseID, a)
	return out.Job
}

func freezeChange(revision int64) jobqueue.PolicyChange {
	if revision%2 == 0 {
		return jobqueue.PolicyChange{ExpectedRevision: revision, Action: jobqueue.PolicyLift}
	}
	return jobqueue.PolicyChange{ExpectedRevision: revision, Action: jobqueue.PolicyHold, Reason: jobqueue.PolicyIncident}
}

func freezeCheckPolicy(t *testing.T, s *FreezeSession, revision int64) {
	t.Helper()
	want := jobqueue.PolicyState{Revision: revision}
	if revision%2 == 0 {
		want.Frozen, want.Reason = true, jobqueue.PolicyIncident
	}
	got, err := s.FreezeStatus(bg)
	must(t, err)
	if got != want {
		t.Fatalf("policy = %+v, want %+v", got, want)
	}
}

func TestFreezeSessionPendingHoldAndNewReview(t *testing.T) {
	base := protectedTestParent(t)
	f, peer := protectedTestFixture(base, "first"), protectedTestFixture(base, "peer")
	art := pairedTestArtifacts(t)
	must(t, InitFreeze(bg, f))
	must(t, InitFreeze(bg, peer))
	s, err := OpenFreeze(bg, f)
	must(t, err)
	a := freezeEnqueue(t, s, f, "0a000001", "", art["alpha"])
	first := freezeCommit(t, s, f, a, art["alpha"])
	b := freezeEnqueue(t, s, f, "0b000002", first.ReleaseID, art["beta"])
	held, err := s.ChangeFreeze(bg, freezeChange(1))
	must(t, err)
	if !held.Changed || !held.Frozen || held.Revision != 2 {
		t.Fatalf("hold did not commit: %+v", held)
	}
	cancelled, err := s.Get(bg, b.Request.ID)
	must(t, err)
	if cancelled.Request != b.Request || cancelled.Status != jobqueue.Cancelled || cancelled.StartedAt != nil ||
		cancelled.FinishedAt == nil || cancelled.Activating || cancelled.CancelRequested || cancelled.Interrupted {
		t.Fatalf("pending job not atomically cancelled: %+v", cancelled)
	}
	must(t, s.Close())

	// A second app with the same owner can deploy while the first app is held.
	other, err := OpenFreeze(bg, peer)
	must(t, err)
	freezeCheckPolicy(t, other, 1)
	freezeCommit(t, other, peer, freezeEnqueue(t, other, peer, "0b000002", "", art["beta"]), art["beta"])
	must(t, other.Close())
	otherDisk := pairedDisk(t, peer)

	s, err = OpenFreeze(bg, f)
	must(t, err)
	freezeCheckPolicy(t, s, 2)
	freezeRead(t, s, f, first.ReleaseID, art["alpha"])
	if _, err := s.Stage(bg, freezeSource(t, base, "held", art["beta"])); !errors.Is(err, jobqueue.ErrPolicyFrozen) {
		t.Fatalf("held stage error = %v", err)
	}
	lifted, err := s.ChangeFreeze(bg, freezeChange(2))
	must(t, err)
	if !lifted.Changed || lifted.Frozen || lifted.Revision != 3 {
		t.Fatalf("lift did not commit: %+v", lifted)
	}
	if _, err := s.Run(bg, b); err == nil {
		t.Fatal("lift resurrected the canceled approval")
	}
	freezeRead(t, s, f, first.ReleaseID, art["alpha"])
	c := freezeEnqueue(t, s, f, "0c000003", first.ReleaseID, art["beta"])
	if c.Request.ReleaseID == b.Request.ReleaseID {
		t.Fatal("new review reused a canceled selection target")
	}
	if _, err := s.Run(bg, b); !errors.Is(err, ErrApproval) {
		t.Fatalf("old approval accepted for a new review: %v", err)
	}
	last := freezeCommit(t, s, f, c, art["beta"])
	must(t, s.Close())
	reopened, err := OpenFreeze(bg, f)
	must(t, err)
	defer reopened.Close()
	freezeCheckPolicy(t, reopened, 3)
	freezeRead(t, reopened, f, last.ReleaseID, art["beta"])
	for _, want := range []jobqueue.Job{first, cancelled, last} {
		got, err := reopened.Get(bg, want.ID)
		must(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("job or timestamps changed on reopen: %+v", got)
		}
	}
	if !reflect.DeepEqual(otherDisk, pairedDisk(t, peer)) {
		t.Fatal("first app changed its independent peer")
	}
}

func TestFreezeSessionOldStageNeverBecomesCurrent(t *testing.T) {
	base := protectedTestParent(t)
	f := protectedTestFixture(base, "epoch")
	must(t, InitFreeze(bg, f))
	s, err := OpenFreeze(bg, f)
	must(t, err)
	art := pairedTestArtifacts(t)["alpha"]
	r, err := s.Stage(bg, freezeSource(t, base, "prior", art))
	must(t, err)
	_, err = s.ChangeFreeze(bg, freezeChange(1))
	must(t, err)
	_, err = s.ChangeFreeze(bg, freezeChange(2))
	must(t, err)
	// The original bytes and inventory are unchanged. Only the epoch differs.
	const id = "ba000001"
	if _, err := s.Submit(bg, id, r, freezeAdmission(f)); !errors.Is(err, jobqueue.ErrPolicyStale) {
		t.Fatalf("pre-hold stage admitted after lift: %v", err)
	}
	if _, err := s.Get(bg, id); !errors.Is(err, jobqueue.ErrUnknown) {
		t.Fatalf("stale review created a job: %v", err)
	}
	unsubmitted, err := s.Stage(bg, freezeSource(t, base, "fresh", art))
	must(t, err)
	must(t, s.Close())
	s, err = OpenFreeze(bg, f)
	must(t, err)
	defer s.Close()
	if _, err := s.Submit(bg, id, r, freezeAdmission(f)); err == nil {
		t.Fatal("a fresh session revived an obsolete stage")
	}
	// The inventory, policy revision and artifact are unchanged. Only the
	// new session identity now distinguishes a prior review from a valid one.
	if _, err := s.Submit(bg, id, unsubmitted, freezeAdmission(f)); !errors.Is(err, ErrApproval) {
		t.Fatalf("a prior-session stage survived unchanged policy: %v", err)
	}
	if _, err := s.Get(bg, id); !errors.Is(err, jobqueue.ErrUnknown) {
		t.Fatalf("a stale session submitted a job: %v", err)
	}
	pairedLink(t, f, "")
	freezeCheckPolicy(t, s, 3)
}

// Park the real worker at each boundary. The hold must return before the
// worker is released; serializing the policy writer behind Run is a failure.
func TestFreezeSessionActivationBoundary(t *testing.T) {
	art := pairedTestArtifacts(t)
	for _, phase := range append([]string{"claimed"}, pairedTestPhases[:]...) {
		t.Run(phase, func(t *testing.T) {
			base := protectedTestParent(t)
			f := protectedTestFixture(base, "switch")
			must(t, InitFreeze(bg, f))
			first, err := OpenFreeze(bg, f)
			must(t, err)
			a := freezeCommit(t, first, f, freezeEnqueue(t, first, f, "ac000001", "", art["alpha"]), art["alpha"])
			must(t, first.Close())
			ctx, cancel := context.WithTimeout(bg, 10*time.Second)
			defer cancel()
			reached, resume := make(chan struct{}), make(chan struct{})
			s, err := openFreeze(ctx, f, func(step string) {
				if step == phase {
					close(reached)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				}
			})
			must(t, err)
			b := freezeEnqueue(t, s, f, "ac000002", a.ReleaseID, art["beta"])
			type runResult struct {
				out Outcome
				err error
			}
			run := make(chan runResult, 1)
			go func() {
				out, err := s.Run(ctx, b)
				run <- runResult{out, err}
			}()
			select {
			case <-reached:
			case r := <-run:
				t.Fatalf("run finished before %s: %v", phase, r.err)
			case <-ctx.Done():
				t.Fatalf("worker never reached %s", phase)
			}
			hold, holdErr := s.ChangeFreeze(ctx, freezeChange(1))
			if ctx.Err() != nil {
				t.Fatal("policy writer blocked behind Run")
			}
			win := phase == "claimed"
			if win {
				must(t, holdErr)
				if !hold.Changed || !hold.Frozen || hold.Revision != 2 {
					t.Fatalf("hold did not win: %+v", hold)
				}
				// Even a lift before the worker resumes must leave it cancelled.
				lift, err := s.ChangeFreeze(ctx, freezeChange(2))
				must(t, err)
				if !lift.Changed || lift.Frozen || lift.Revision != 3 {
					t.Fatalf("failed pre-resume lift: %+v", lift)
				}
			} else if !errors.Is(holdErr, jobqueue.ErrPolicyBusy) || hold != (jobqueue.PolicyResult{}) {
				t.Fatalf("hold changed an unresolved switch: %+v, %v", hold, holdErr)
			}
			close(resume)
			var result runResult
			select {
			case result = <-run:
			case <-ctx.Done():
				t.Fatal("worker did not finish")
			}
			must(t, s.Close())
			saved, err := OpenFreeze(bg, f)
			must(t, err)
			defer saved.Close()
			got, err := saved.Get(bg, b.Request.ID)
			must(t, err)
			if got.Request != b.Request || got.StartedAt == nil || got.FinishedAt == nil || got.Activating ||
				got.CancelRequested || got.Interrupted || !reflect.DeepEqual(got, result.out.Job) {
				t.Fatalf("terminal receipt mismatch: %+v, %+v (%v)", got, result.out, result.err)
			}
			if win {
				if got.Status != jobqueue.Cancelled || !errors.Is(result.err, ErrCancelled) || result.out.Proof != (release.Proof{}) {
					t.Fatalf("late worker crossed the hold: %+v, %v", result.out, result.err)
				}
				freezeCheckPolicy(t, saved, 3)
				freezeRead(t, saved, f, a.ReleaseID, art["alpha"])
			} else {
				must(t, result.err)
				if got.Status != jobqueue.Completed || result.out.Proof.Current != b.Request.ReleaseID {
					t.Fatalf("winning switch lost its durable outcome: %+v", result.out)
				}
				freezeCheckPolicy(t, saved, 1)
				freezeRead(t, saved, f, got.ReleaseID, art["beta"])
				_, err := saved.ChangeFreeze(bg, freezeChange(1))
				must(t, err)
				freezeCheckPolicy(t, saved, 2)
			}
		})
	}
}

func TestFreezeSessionPendingRecoveryNeverDispatches(t *testing.T) {
	base := protectedTestParent(t)
	f := protectedTestFixture(base, "orphan")
	must(t, InitFreeze(bg, f))
	s, err := OpenFreeze(bg, f)
	must(t, err)
	a := freezeEnqueue(t, s, f, "ad000001", "", pairedTestArtifacts(t)["alpha"])
	must(t, s.Close())
	before := pairedDisk(t, f)
	if other, err := OpenFreeze(bg, f); other != nil || !errors.Is(err, ErrReconcile) {
		t.Fatalf("clean open adopted pending approval: %v", err)
	}
	if !reflect.DeepEqual(before, pairedDisk(t, f)) {
		t.Fatal("clean open modified an orphaned pair")
	}
	var previous jobqueue.Job
	for visit := 0; visit < 2; visit++ {
		must(t, RecoverFreeze(bg, f))
		other, err := OpenFreeze(bg, f)
		must(t, err)
		got, err := other.Get(bg, a.Request.ID)
		must(t, err)
		if got.Request != a.Request || got.Status != jobqueue.Failed || !got.Interrupted || got.StartedAt != nil ||
			got.FinishedAt == nil || (visit != 0 && !reflect.DeepEqual(got, previous)) {
			t.Fatalf("unconfirmed orphan was not retired exactly once: %+v", got)
		}
		if _, err := other.Run(bg, a); !errors.Is(err, jobqueue.ErrIdle) {
			t.Fatalf("recovery made a job runnable: %v", err)
		}
		must(t, other.Close())
		pairedLink(t, f, "")
		previous = got
	}
}

func TestFreezeSessionRejectsForeignAndPriorProfiles(t *testing.T) {
	base := protectedTestParent(t)
	active, twin := protectedTestFixture(base, "active"), protectedTestFixture(base, "twin")
	twin.Domain = active.Domain
	legacy, inert, policy := protectedTestFixture(base, "legacy"), protectedTestFixture(base, "inert"), protectedTestFixture(base, "policy")
	standalone := protectedTestFixture(base, "standalone")
	q, err := jobqueue.Init(bg, standalone.Ledger, standalone.Owner, jobqueue.Limits{})
	must(t, err)
	must(t, q.Close())
	must(t, standalone.Workspace.Init(bg))
	must(t, InitFreeze(bg, active))
	must(t, InitFreeze(bg, twin))
	must(t, InitPaired(bg, legacy))
	must(t, InitProtected(bg, inert))
	must(t, InitProtectedPolicy(bg, policy))
	before := pairedDisk(t, active, twin, legacy, inert, policy, standalone)
	wrongPair, wrongOwner, wrongDomain := active, active, active
	wrongPair.Workspace = twin.Workspace
	wrongOwner.Owner.EnvironmentID++
	wrongDomain.Domain = "wrong.example.test"
	for _, bad := range []Fixture{wrongPair, wrongOwner, wrongDomain, legacy, inert, policy, standalone} {
		if s, err := OpenFreeze(bg, bad); err == nil {
			_ = s.Close()
			t.Fatal("adopted a foreign fixture")
		}
		if RecoverFreeze(bg, bad) == nil || InitFreeze(bg, bad) == nil {
			t.Fatal("recovered or adopted a foreign fixture")
		}
	}
	if old, err := Open(bg, active); err == nil {
		_ = old.Close()
		t.Fatal("standalone session admitted freeze-enabled pair")
	}
	if _, err := ValidateProtected(bg, active); err == nil {
		t.Fatal("identity-only reader admitted executable pair")
	}
	if old, err := OpenPaired(bg, active); err == nil {
		_ = old.Close()
		t.Fatal("legacy session admitted freeze-enabled pair")
	}
	if _, err := ChangeProtectedPolicy(bg, active, freezeChange(1)); err == nil {
		t.Fatal("policy-only session changed an executable pair")
	}
	if !reflect.DeepEqual(before, pairedDisk(t, active, twin, legacy, inert, policy, standalone)) {
		t.Fatal("refusal changed bytes, permissions, inodes or membership")
	}
}

// Interrupt only the same-process test observer. This checks the durable
// evidence left at each boundary, not an OS crash or power-loss guarantee.
func TestFreezeSessionInterruptedSwitch(t *testing.T) {
	a := pairedTestArtifacts(t)["alpha"]
	for _, phase := range []string{"barrier", "switched", "accepted", "acked"} {
		t.Run(phase, func(t *testing.T) {
			base := protectedTestParent(t)
			f := protectedTestFixture(base, "resume")
			must(t, InitFreeze(bg, f))
			stop := errors.New("test interruption")
			s, err := openFreeze(bg, f, func(step string) {
				if step == phase {
					panic(stop)
				}
			})
			must(t, err)
			request := freezeEnqueue(t, s, f, "ae000001", "", a)
			func() {
				defer func() {
					if got := recover(); got != stop {
						t.Fatalf("did not unwind at requested phase %q: %v", phase, got)
					}
				}()
				_, _ = s.Run(bg, request)
			}()
			must(t, s.Close())
			before := pairedDisk(t, f)
			if clean, err := OpenFreeze(bg, f); clean != nil || !errors.Is(err, ErrReconcile) {
				t.Fatalf("clean open admitted unfinished switch: %v", err)
			}
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("clean open changed unfinished switch")
			}
			must(t, RecoverFreeze(bg, f))
			recovered, err := OpenFreeze(bg, f)
			must(t, err)
			defer recovered.Close()
			got, err := recovered.Get(bg, request.Request.ID)
			must(t, err)
			if got.Request != request.Request || got.FinishedAt == nil || got.Activating || got.CancelRequested {
				t.Fatalf("recovery left unresolved job: %+v", got)
			}
			if pairedAcceptedPhase(phase) {
				if got.Status != jobqueue.Completed || got.Interrupted {
					t.Fatalf("accepted result was lost: %+v", got)
				}
				freezeRead(t, recovered, f, got.ReleaseID, a)
			} else {
				if got.Status != jobqueue.Failed || !got.Interrupted {
					t.Fatalf("unaccepted switch was not retired: %+v", got)
				}
				pairedLink(t, f, "")
			}
			if _, err := recovered.Run(bg, request); !errors.Is(err, jobqueue.ErrIdle) {
				t.Fatalf("recovery replayed prior work: %v", err)
			}
			_, err = recovered.ChangeFreeze(bg, freezeChange(1))
			must(t, err)
			freezeCheckPolicy(t, recovered, 2)
		})
	}
}

// The session still owns the original lease after the rename, but the named
// peer no longer matches. A same-owner, same-scope second pair is not a substitute.
func TestFreezeSessionHeldPeerReplacement(t *testing.T) {
	base := protectedTestParent(t)
	a, b := protectedTestFixture(base, "source"), protectedTestFixture(base, "twin")
	b.Domain = a.Domain
	must(t, InitFreeze(bg, a))
	must(t, InitFreeze(bg, b))
	before := pairedDisk(t, a, b)
	s, err := OpenFreeze(bg, a)
	must(t, err)
	parked := filepath.Join(base, "parked")
	must(t, os.Rename(a.Workspace.Root, parked))
	must(t, os.Rename(b.Workspace.Root, a.Workspace.Root))
	if state, err := s.FreezeStatus(bg); err == nil || state != (jobqueue.PolicyState{}) {
		t.Fatalf("observed a replaced peer: %+v, %v", state, err)
	}
	if result, err := s.ChangeFreeze(bg, freezeChange(1)); err == nil || result != (jobqueue.PolicyResult{}) {
		t.Fatalf("hold accepted a replaced peer: %+v, %v", result, err)
	}
	must(t, s.Close())
	must(t, os.Rename(a.Workspace.Root, b.Workspace.Root))
	must(t, os.Rename(parked, a.Workspace.Root))
	if !reflect.DeepEqual(before, pairedDisk(t, a, b)) {
		t.Fatal("peer refusal changed either fixture")
	}
	for _, f := range []Fixture{a, b} {
		restored, err := OpenFreeze(bg, f)
		must(t, err)
		freezeCheckPolicy(t, restored, 1)
		must(t, restored.Close())
	}
}

func TestFreezeSessionDetachedSourcesOnly(t *testing.T) {
	base := protectedTestParent(t)
	a, b := protectedTestFixture(base, "detached"), protectedTestFixture(base, "other")
	must(t, InitFreeze(bg, a))
	must(t, InitFreeze(bg, b))
	art := pairedTestArtifacts(t)["alpha"]
	real := freezeSource(t, base, "real", art)
	alias := filepath.Join(base, "alias")
	must(t, os.Symlink(real.Dir, alias))
	before := pairedDisk(t, a, b)
	s, err := OpenFreeze(bg, a)
	must(t, err)
	for _, dir := range []string{
		base, a.Ledger, a.Workspace.Root, filepath.Join(a.Workspace.Root, "releases"),
		filepath.Join(b.Workspace.Root, "releases"), alias,
	} {
		if _, err := s.Stage(bg, release.Source{Dir: dir, Commit: art.Commit}); !errors.Is(err, ErrFixture) {
			t.Fatalf("expected managed or aliased source refusal, got %v", err)
		}
	}
	must(t, s.Close())
	if !reflect.DeepEqual(before, pairedDisk(t, a, b)) {
		t.Fatal("rejected source changed either fixture")
	}
}

func TestFreezeSessionLostPeerCannotClaim(t *testing.T) {
	base := protectedTestParent(t)
	f := protectedTestFixture(base, "review")
	must(t, InitFreeze(bg, f))
	s, err := OpenFreeze(bg, f)
	must(t, err)
	approval := freezeEnqueue(t, s, f, "aa000001", "", pairedTestArtifacts(t)["alpha"])
	before, err := s.Get(bg, approval.Request.ID)
	must(t, err)
	parked := filepath.Join(base, "parked")
	must(t, os.Rename(f.Workspace.Root, parked))
	if _, err := s.Get(bg, before.ID); err == nil {
		t.Fatal("lost workspace still exposed the job")
	}
	if out, err := s.Run(bg, approval); err == nil || out != (Outcome{}) {
		t.Fatalf("lost workspace allowed claim: %+v, %v", out, err)
	}
	must(t, os.Rename(parked, f.Workspace.Root))
	after, err := s.Get(bg, before.ID)
	must(t, err)
	if before.Status != jobqueue.Pending || !reflect.DeepEqual(before, after) {
		t.Fatalf("lost peer changed pending review before admission: %+v", after)
	}
	pairedLink(t, f, "")
	must(t, s.Close())
	must(t, RecoverFreeze(bg, f))
	pairedLink(t, f, "")
}
