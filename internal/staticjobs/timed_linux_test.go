// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

var timedStart = time.Date(2025, time.February, 2, 12, 0, 0, 0, time.UTC)

func timedConfig(f Fixture, window bool) jobqueue.TimedSnapshot {
	out := jobqueue.TimedSnapshot{
		Domain: f.Domain, Target: jobqueue.PrimarySite, Trigger: jobqueue.AutomaticTrigger,
		Rollout: jobqueue.RolloutEnabled, Rows: []freezeschedule.Row{},
	}
	if window {
		end := timedStart.Add(2 * time.Minute)
		out.Rows = append(out.Rows, freezeschedule.Row{ID: 41, StartsAt: timedStart, EndsAt: &end})
	}
	return out
}

func timedTestClock() (func() time.Time, func(time.Time)) {
	var v atomic.Int64
	v.Store(timedStart.Add(-time.Minute).UnixMicro())
	return func() time.Time { return time.UnixMicro(v.Load()).UTC() },
		func(t time.Time) { v.Store(t.UnixMicro()) }
}

func timedStageFor(t *testing.T, s *TimedSession, f Fixture, id string, a pairedArtifact) (TimedStage, release.Source) {
	t.Helper()
	src := freezeSource(t, filepath.Dir(f.Ledger), id, a)
	staged, err := s.Stage(bg, src)
	must(t, err)
	p := staged.Artifact()
	if p.ID == "" || p.SHA256 != a.Tree || p.IndexSHA256 != a.Index {
		t.Fatal("stage differed from independently pinned artifact")
	}
	return staged, src
}

func timedReviewFor(t *testing.T, s *TimedSession, id string, stage TimedStage, f Fixture) TimedReview {
	t.Helper()
	r, err := s.Review(bg, id, stage)
	must(t, err)
	view := r.Intent()
	if view.Owner != f.Owner || view.Request.ID != id || view.Request.Domain != f.Domain ||
		view.Request.ReleaseID != stage.Artifact().ID || view.Revision <= 0 || len(view.ReviewID) != 64 ||
		view.TargetTree != stage.Artifact().SHA256 || view.TargetIndex != stage.Artifact().IndexSHA256 {
		t.Fatal("wrong review")
	}
	return r
}

func timedAdmit(t *testing.T, s *TimedSession, r TimedReview) (jobqueue.Job, TimedApproval) {
	t.Helper()
	want := r.Intent()
	pending, err := s.Submit(bg, r, TimedAdmission{Approved: true, Intent: want})
	must(t, err)
	if pending.Request != want.Request || pending.Owner != want.Owner || pending.Status != jobqueue.Pending ||
		pending.StartedAt != nil || pending.FinishedAt != nil {
		t.Fatal("wrong pending row")
	}
	return pending, TimedApproval{Approved: true, Intent: want}
}

func timedRead(t *testing.T, s *TimedSession, f Fixture, id string, fixture pairedArtifact) {
	t.Helper()
	pairedLink(t, f, id)
	p, err := s.Inspect(bg)
	must(t, err)
	if id == "" {
		if p != (release.Proof{}) {
			t.Fatal("expected no selected artifact")
		}
		return
	}
	b, checked, err := s.VerifiedIndex(bg, id)
	must(t, err)
	if p != checked || p.Current != id || p.SHA256 != fixture.Tree || p.IndexSHA256 != fixture.Index ||
		!bytes.Equal(b, fixture.Files["index.html"]) {
		t.Fatal("selected index disagreed with independently pinned bytes")
	}
	for name, want := range fixture.Files {
		got, err := os.ReadFile(filepath.Join(f.Workspace.Root, "current", filepath.FromSlash(name)))
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("selected tree differed from synthetic fixture")
		}
	}
}

func timedRunOK(t *testing.T, s *TimedSession, f Fixture, a TimedApproval, fixture pairedArtifact) jobqueue.Job {
	t.Helper()
	out, err := s.Run(bg, a)
	must(t, err)
	i := a.Intent
	if out.Job.Status != jobqueue.Completed || out.Job.Request != i.Request || !out.Proof.Changed ||
		out.Proof.Current != i.Request.ReleaseID || out.Proof.Previous != i.Before ||
		out.Proof.SHA256 != i.TargetTree || out.Proof.IndexSHA256 != i.TargetIndex {
		t.Fatal("unexpected activation proof")
	}
	timedRead(t, s, f, i.Request.ReleaseID, fixture)
	return out.Job
}

func TestTimedSessionPinnedDeployAndUpdate(t *testing.T) {
	f := protectedTestFixture(protectedTestParent(t), "pinned")
	clock, _ := timedTestClock()
	must(t, InitTimed(bg, f, timedConfig(f, false), clock))
	s, err := OpenTimed(bg, f, clock)
	must(t, err)
	defer s.Close()
	reject := func(got *TimedSession, err error) {
		t.Helper()
		if got != nil || !errors.Is(err, jobqueue.ErrLocked) {
			t.Fatal("a second coordinator did not see the live ledger lease")
		}
	}
	reject(OpenTimed(bg, f, clock))
	art := pairedTestArtifacts(t)
	alpha, src := timedStageFor(t, s, f, "alpha", art["alpha"])
	timedRead(t, s, f, "", pairedArtifact{})
	r := timedReviewFor(t, s, "da000001", alpha, f)
	if r.Intent().Before != "" || r.Intent().Request.Type != jobqueue.Deploy {
		t.Fatal("not reviewed as a first selection")
	}
	// The candidate is the verified private copy, not the mutable source.
	must(t, os.WriteFile(filepath.Join(src.Dir, "index.html"), []byte("not reviewed"), 0600))
	a := r.Intent()
	a.TargetIndex = strings.Repeat("b", 64)
	if _, err := s.Submit(bg, r, TimedAdmission{Approved: true, Intent: a}); !errors.Is(err, ErrApproval) {
		t.Fatal("admission accepted a different candidate index")
	}
	_, first := timedAdmit(t, s, r)
	firstBad := first
	firstBad.Intent.Revision++
	if _, err := s.Run(bg, firstBad); !errors.Is(err, ErrApproval) {
		t.Fatal("run accepted a different policy revision")
	}
	j := timedRunOK(t, s, f, first, art["alpha"])

	beta, _ := timedStageFor(t, s, f, "beta", art["beta"])
	u := timedReviewFor(t, s, "da000002", beta, f)
	view := u.Intent()
	if view.Before != j.ReleaseID || view.BeforeTree != art["alpha"].Tree ||
		view.BeforeIndex != art["alpha"].Index || view.Request.Type != jobqueue.Update {
		t.Fatal("the update did not pin the exact previous artifact")
	}
	_, next := timedAdmit(t, s, u)
	// Both artifact fingerprint pairs are part of the execution decision.
	bad := next
	bad.Intent.BeforeTree = strings.Repeat("c", 64)
	if _, err := s.Run(bg, bad); !errors.Is(err, ErrApproval) {
		t.Fatal("run accepted unreviewed previous content")
	}
	timedRunOK(t, s, f, next, art["beta"])
	must(t, s.Close())

	fresh, err := OpenTimed(bg, f, clock)
	must(t, err)
	defer fresh.Close()
	timedRead(t, fresh, f, view.Request.ReleaseID, art["beta"])
	if _, err := fresh.Review(bg, "da000003", beta); !errors.Is(err, ErrApproval) {
		t.Fatal("a closed session's stage authorized new work")
	}
	if _, err := fresh.Submit(bg, u, TimedAdmission{Approved: true, Intent: view}); !errors.Is(err, ErrApproval) {
		t.Fatal("a closed session's timed review authorized a fresh admission")
	}
	previous, err := fresh.Get(bg, j.ID)
	must(t, err)
	if !reflect.DeepEqual(j, previous) {
		t.Fatal("the earlier job changed")
	}
}

func TestTimedSessionNaturalWindowBeforeSubmit(t *testing.T) {
	f := protectedTestFixture(protectedTestParent(t), "between")
	clock, set := timedTestClock()
	must(t, InitTimed(bg, f, timedConfig(f, true), clock))
	s, err := OpenTimed(bg, f, clock)
	must(t, err)
	defer s.Close()
	art := pairedTestArtifacts(t)["alpha"]
	stage, _ := timedStageFor(t, s, f, "ignored", art)
	r1 := timedReviewFor(t, s, "da000001", stage, f)
	set(timedStart.Add(2 * time.Minute)) // the entire finite freeze elapsed
	old := TimedAdmission{Approved: true, Intent: r1.Intent()}
	if _, err := s.Submit(bg, r1, old); !errors.Is(err, jobqueue.ErrPolicyStale) {
		t.Fatalf("skipped window did not invalidate a timed admission: %v", err)
	}
	if _, err := s.Get(bg, r1.Intent().Request.ID); !errors.Is(err, jobqueue.ErrUnknown) {
		t.Fatal("a denied admission created work")
	}
	r2 := timedReviewFor(t, s, "da000001", stage, f)
	r3 := timedReviewFor(t, s, "da000001", stage, f) // same instant and same epoch
	if r1.Intent().ReviewID == r2.Intent().ReviewID || r2.Intent().ReviewID == r3.Intent().ReviewID {
		t.Fatal("explicit reviews reused an authorization identity")
	}
	if _, err := s.Submit(bg, r2, old); !errors.Is(err, ErrApproval) {
		t.Fatal("a new review silently revived old admission approval")
	}
	_, next := timedAdmit(t, s, r2)
	if _, err := s.Run(bg, TimedApproval{Approved: true, Intent: old.Intent}); !errors.Is(err, ErrApproval) {
		t.Fatal("a new review silently revived old run approval")
	}
	timedRunOK(t, s, f, next, art)
}

func TestTimedSessionWindowAtClaimAndBarrier(t *testing.T) {
	for _, step := range []string{"before-claim", "claimed", "barrier"} {
		t.Run(step, func(t *testing.T) {
			f := protectedTestFixture(protectedTestParent(t), "boundary")
			clock, set := timedTestClock()
			must(t, InitTimed(bg, f, timedConfig(f, true), clock))
			var s *TimedSession
			seen := false
			s, err := openTimed(bg, f, clock, func(p string) {
				if p == step {
					seen = true
					set(timedStart)
					if p == "barrier" {
						// Explicit mutations still lose to an existing slot.
						if _, err := s.ChangeRollout(bg, 1, jobqueue.RolloutPaused); !errors.Is(err, jobqueue.ErrPolicyBusy) {
							t.Fatalf("pause crossed a reserved activation: %v", err)
						}
					}
				}
			})
			must(t, err)
			defer s.Close()
			art := pairedTestArtifacts(t)["alpha"]
			stage, _ := timedStageFor(t, s, f, "alpha", art)
			_, a := timedAdmit(t, s, timedReviewFor(t, s, "da000001", stage, f))
			if step == "before-claim" {
				set(timedStart)
			}
			if step == "barrier" {
				timedRunOK(t, s, f, a, art)
				if !seen {
					t.Fatal("did not cross the reservation cut")
				}
				return
			}
			out, err := s.Run(bg, a)
			if !errors.Is(err, ErrCancelled) || !errors.Is(err, jobqueue.ErrPolicyFrozen) ||
				out.Job.Request != a.Intent.Request || out.Job.Status != jobqueue.Cancelled ||
				(out.Job.StartedAt != nil) != (step == "claimed") || out.Proof != (release.Proof{}) {
				t.Fatalf("window was not enforced at %s: %+v %v", step, out, err)
			}
			if _, active, err := s.q.Attempt(bg); err != nil || active || seen != (step == "claimed") {
				t.Fatal("policy denial left a slot or did not reach its cut")
			}
			timedRead(t, s, f, "", pairedArtifact{})
			set(timedStart.Add(2 * time.Minute))
			if _, err := s.Run(bg, a); !errors.Is(err, jobqueue.ErrIdle) {
				t.Fatal("ending the window revived cancelled work")
			}
		})
	}
}

func TestTimedSessionTrustedLane(t *testing.T) {
	for _, name := range []string{"primary-automatic-paused", "primary-manual-paused", "preview-automatic-frozen-paused"} {
		t.Run(name, func(t *testing.T) {
			f := protectedTestFixture(protectedTestParent(t), "lane")
			clock, set := timedTestClock()
			config := timedConfig(f, true)
			config.Rollout = jobqueue.RolloutPaused
			if strings.Contains(name, "manual") {
				config.Trigger = jobqueue.ManualTrigger
			}
			if strings.Contains(name, "preview") {
				set(timedStart)
				config.Target, config.PreviewParent = jobqueue.PreviewSite, "parent.example.test"
			}
			must(t, InitTimed(bg, f, config, clock))
			s, err := OpenTimed(bg, f, clock)
			must(t, err)
			defer s.Close()
			art := pairedTestArtifacts(t)["alpha"]
			stage, _ := timedStageFor(t, s, f, "staging", art)
			if config.Target == jobqueue.PrimarySite && config.Trigger == jobqueue.AutomaticTrigger {
				if _, err := s.Review(bg, "da000001", stage); !errors.Is(err, jobqueue.ErrPolicyPaused) {
					t.Fatalf("a primary automatic review bypassed the persisted pause: %v", err)
				}
				timedRead(t, s, f, "", pairedArtifact{})
				return
			}
			if _, err := s.ChangeRollout(bg, 1, jobqueue.RolloutEnabled); !errors.Is(err, jobqueue.ErrTransition) {
				t.Fatal("caller changed rollout state for a non-automatic primary")
			}
			_, a := timedAdmit(t, s, timedReviewFor(t, s, "da000001", stage, f))
			timedRunOK(t, s, f, a, art)
		})
	}
}

func TestTimedSessionPauseAndResumeDuringClaim(t *testing.T) {
	f := protectedTestFixture(protectedTestParent(t), "pause")
	clock, _ := timedTestClock()
	must(t, InitTimed(bg, f, timedConfig(f, false), clock))
	var s *TimedSession
	edited := false
	s, err := openTimed(bg, f, clock, func(step string) {
		if step != "claimed" || edited {
			return
		}
		edited = true
		p, err := s.ChangeRollout(bg, 1, jobqueue.RolloutPaused)
		must(t, err)
		if !p.Changed || p.Revision != 3 || p.Rollout != jobqueue.RolloutPaused {
			t.Fatal("pause was not durable")
		}
		p, err = s.ChangeRollout(bg, 3, jobqueue.RolloutEnabled)
		must(t, err)
		if !p.Changed || p.Revision != 5 || p.Rollout != jobqueue.RolloutEnabled {
			t.Fatal("resume was not durable")
		}
	})
	must(t, err)
	defer s.Close()
	art := pairedTestArtifacts(t)["alpha"]
	old, _ := timedStageFor(t, s, f, "first", art)
	_, cancelled := timedAdmit(t, s, timedReviewFor(t, s, "da000001", old, f))
	out, err := s.Run(bg, cancelled)
	if !edited || !errors.Is(err, jobqueue.ErrPolicyStale) || !errors.Is(err, ErrCancelled) ||
		out.Job.Status != jobqueue.Cancelled || out.Job.Activating || out.Job.CancelRequested {
		t.Fatal("pause/resume revived prior intent")
	}
	fresh, _ := timedStageFor(t, s, f, "second", art)
	_, next := timedAdmit(t, s, timedReviewFor(t, s, "da000002", fresh, f))
	timedRunOK(t, s, f, next, art)
}

func TestTimedSessionCannotMixProfilesOrPeers(t *testing.T) {
	base := protectedTestParent(t)
	f, peer, legacy := protectedTestFixture(base, "local"), protectedTestFixture(base, "other"), protectedTestFixture(base, "legacy")
	clock, _ := timedTestClock()
	bad := timedConfig(f, false)
	bad.Rows = nil
	if err := InitTimed(bg, f, bad, clock); !errors.Is(err, jobqueue.ErrInvalid) {
		t.Fatal("partial snapshot accepted")
	}
	for _, n := range []string{f.Ledger, f.Workspace.Root} {
		if _, err := os.Lstat(n); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid snapshot already created fixture state")
		}
	}
	must(t, InitTimed(bg, f, timedConfig(f, false), clock))
	// Same owner, domain, environment and parent; different immutable pair.
	peer.Domain = f.Domain
	must(t, InitTimed(bg, peer, timedConfig(peer, false), clock))
	must(t, InitFreeze(bg, legacy))
	before := pairedDisk(t, f, peer, legacy)
	if s, err := OpenTimed(bg, legacy, clock); s != nil || !errors.Is(err, jobqueue.ErrLab) {
		t.Fatal("NJQ4 opened as NJQ5")
	}
	if s, err := OpenFreeze(bg, f); s != nil || !errors.Is(err, jobqueue.ErrLab) {
		t.Fatal("NJQ5 opened as NJQ4")
	}
	mix := f
	mix.Workspace = peer.Workspace
	if s, err := OpenTimed(bg, mix, clock); s != nil || !errors.Is(err, ErrReconcile) {
		t.Fatal("clean open mixed sibling fixtures")
	}
	if err := RecoverTimed(bg, mix, clock); !errors.Is(err, ErrReconcile) {
		t.Fatal("recovery mixed sibling fixtures")
	}
	if err := InitTimed(bg, f, timedConfig(f, false), clock); err == nil {
		t.Fatal("initialized a previously bound pair")
	}
	if !reflect.DeepEqual(before, pairedDisk(t, f, peer, legacy)) {
		t.Fatal("a refused profile/peer check changed data")
	}
	s, err := OpenTimed(bg, f, clock)
	must(t, err)
	must(t, s.Close())
}

func TestTimedSessionUnavailableClockStopsLiveWork(t *testing.T) {
	f := protectedTestFixture(protectedTestParent(t), "clock")
	clock, set := timedTestClock()
	must(t, InitTimed(bg, f, timedConfig(f, true), clock))
	s, err := OpenTimed(bg, f, clock)
	must(t, err)
	stage, _ := timedStageFor(t, s, f, "open", pairedTestArtifacts(t)["alpha"])
	j, a := timedAdmit(t, s, timedReviewFor(t, s, "da000001", stage, f))
	set(time.Unix(0, 0))
	if _, err := s.Run(bg, a); !errors.Is(err, ErrReconcile) {
		t.Fatalf("missing clock did not stop execution: %v", err)
	}
	set(timedStart.Add(2 * time.Minute))
	if _, err := s.Run(bg, a); !errors.Is(err, ErrReconcile) {
		t.Fatal("session reused the pending intent after unknown time")
	}
	got, err := s.Get(bg, j.ID)
	must(t, err)
	if !reflect.DeepEqual(j, got) {
		t.Fatal("no-time refusal changed a pending row")
	}
	must(t, s.Close())
	noClock := func() time.Time { t.Fatal("recovery sampled time"); return time.Time{} }
	must(t, RecoverTimed(bg, f, noClock))
	s, err = OpenTimed(bg, f, noClock)
	must(t, err)
	defer s.Close()
	got, err = s.Get(bg, j.ID)
	must(t, err)
	if got.Status != jobqueue.Failed || !got.Interrupted || got.Request != j.Request {
		t.Fatalf("recovery started or lost the old pending job: %+v", got)
	}
	timedRead(t, s, f, "", pairedArtifact{})
}
