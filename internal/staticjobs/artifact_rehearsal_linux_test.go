// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

const (
	rehearsalAt0 = "2026-12-15T10:00:00Z"
	rehearsalAt1 = "2026-12-15T10:00:01Z"
	rehearsalAt2 = "2026-12-15T10:00:02Z"
	rehearsalAt3 = "2026-12-15T10:00:03Z"
	rehearsalAt4 = "2026-12-15T10:00:04Z"
	rehearsalAt5 = "2026-12-15T10:00:05Z"
	rehearsalAt6 = "2026-12-15T10:00:06Z"
	rehearsalAt7 = "2026-12-15T10:00:07Z"
)

func fixedEx(t *testing.T) (string, ArtifactExercise) {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("ordinary fixture user required")
	}
	p, err := os.MkdirTemp("/tmp", "noust-artifact-integration-")
	artifactMust(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(p) })
	e := ArtifactExercise{Schema: ArtifactSchema, Start: rehearsalAt0, Rollout: string(jobqueue.RolloutEnabled)}
	for i, label := range []string{"north", "south"} {
		r := filepath.Join(p, "noust-static-reuse-"+label)
		b := filepath.Join(p, "noust-static-artifact-"+label)
		src := filepath.Join(r, "candidate")
		active := filepath.Join(r, "active")
		for _, d := range []string{filepath.Join(src, "dist/assets"), filepath.Join(active, "node_modules")} {
			artifactMust(t, os.MkdirAll(d, 0700))
		}
		artifactWrite(t, filepath.Join(src, "dist/index.html"), "<!doctype html>\n<title>"+label+" sample</title>\n")
		artifactWrite(t, filepath.Join(src, "dist/assets/style.css"), "/* "+label+" fixture */\n")
		artifactWrite(t, filepath.Join(src, "package-lock.json"), "{\"lockfileVersion\":3}\n")
		artifactWrite(t, filepath.Join(active, "package-lock.json"), "{\"lockfileVersion\":3}\n")
		facts := "{\"node\":\"v22.0.0\",\"npm\":\"10.5.1\"}\n"
		artifactWrite(t, filepath.Join(r, "runtime.json"), facts)
		artifactWrite(t, filepath.Join(active, "node_modules/.noust-runtime.json"), facts)
		build, err := staticbuild.Inspect(context.Background(), src, nil)
		artifactMust(t, err)
		_, err = staticbuild.Prepare(context.Background(), src, nil, build.ReviewSHA256, b)
		artifactMust(t, err)
		reuse, err := staticbuild.PlanReuse(context.Background(), staticbuild.ReuseInput{
			Root: r, Bundle: b, BuildReview: build.ReviewSHA256,
		})
		artifactMust(t, err)
		if reuse.Status != staticbuild.ReuseStageable {
			t.Fatalf("sample reuse plan not stageable: %+v", reuse)
		}
		clocks := ArtifactClocks{rehearsalAt1, rehearsalAt2, rehearsalAt3}
		if i != 0 {
			clocks = ArtifactClocks{rehearsalAt4, rehearsalAt5, rehearsalAt6}
		}
		e.Steps = append(e.Steps, ArtifactStep{Fixture: r, Bundle: b, BuildReview: build.ReviewSHA256,
			ReuseReview: reuse.ReviewSHA256, ArtifactClocks: clocks})
	}
	return filepath.Join(p, "noust-artifact-fixture-test"), e
}

func artifactMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func artifactWrite(t *testing.T, p, b string) {
	t.Helper()
	artifactMust(t, os.WriteFile(p, []byte(b), 0600))
}

func artifactAbsent(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal materialized a fixture")
	}
}

func artifactPermits(p ArtifactPlan) ArtifactPermits {
	return ArtifactPermits{Plan: p.Review, Admit: true, RehearseSelection: true}
}

func TestArtifactRehearsalExactProvenanceAndSelection(t *testing.T) {
	ctx := context.Background()
	root, e := fixedEx(t)
	p, err := PlanArtifacts(ctx, root, e)
	artifactMust(t, err)
	artifactAbsent(t, root)
	if p.Steps[0].BuildReview != e.Steps[0].BuildReview || p.Steps[1].ReuseReview != e.Steps[1].ReuseReview ||
		p.Steps[0].Content.TreeSHA256 == p.Steps[1].Content.TreeSHA256 {
		t.Fatal("plan did not preserve independently reviewed, distinct payload provenance")
	}
	raw, err := json.Marshal(p)
	artifactMust(t, err)
	if strings.Contains(string(raw), "/tmp/") || strings.Contains(string(raw), "v22.0.0") {
		t.Fatal("plan included a synthetic source path or unneeded runtime fact")
	}
	for _, other := range []ArtifactPermits{
		{Plan: p.Review, RehearseSelection: true}, {Plan: p.Review, Admit: true},
	} {
		if _, err := RunArtifacts(ctx, root, e, other); !errors.Is(err, ErrApproval) {
			t.Fatal("a plan was used as a permit")
		}
		artifactAbsent(t, root)
	}
	branch := root + "-other"
	if _, err := RunArtifacts(ctx, branch, e, artifactPermits(p)); !errors.Is(err, ErrArtifactReview) {
		t.Fatal("same run plan was replayed at another root")
	}
	artifactAbsent(t, branch)

	r, err := RunArtifacts(ctx, root, e, artifactPermits(p))
	artifactMust(t, err)
	if len(r.Steps) != 2 || r.Steps[0].Result != "selected" || r.Steps[1].Result != "selected" ||
		len(r.History) != 2 || r.History[0].Type != jobqueue.Deploy || r.History[1].Type != jobqueue.Update ||
		r.Selected == nil || r.Selected.Current != r.History[1].ReleaseID ||
		!proofPins(*r.Selected, p.Steps[1].Content) {
		t.Fatalf("incorrect final selection: %+v", r)
	}
	workspace := filepath.Join(root, "workspace")
	for i, row := range r.History {
		if row.Status != jobqueue.Completed || row.ID != p.Steps[i].JobID {
			t.Fatal("stage and durable jobs not correlated")
		}
		want, err := os.ReadFile(filepath.Join(e.Steps[i].Bundle, "payload/assets/style.css"))
		artifactMust(t, err)
		got, err := os.ReadFile(filepath.Join(workspace, "releases", row.ReleaseID, "assets/style.css"))
		artifactMust(t, err)
		if string(got) != string(want) {
			t.Fatal("release bytes differ from the independently reviewed bundle")
		}
	}
	if _, err := (release.PrivateWorkspace{Root: workspace}).Inspect(ctx); err == nil {
		t.Fatal("ordinary release reader adopted the guarded rehearsal")
	}
	if _, err := RunArtifacts(ctx, root, e, artifactPermits(p)); err == nil {
		t.Fatal("prior root could run the same approvals again")
	}
	for i, step := range e.Steps {
		for _, at := range []string{step.Fixture, step.Bundle, filepath.Join(root, sampleName(i))} {
			dest := filepath.Join(filepath.Dir(root), "removed-"+filepath.Base(at))
			artifactMust(t, os.Rename(at, dest))
		}
	}
	i, err := InspectArtifacts(ctx, root, ArtifactTime(rehearsalAt7))
	artifactMust(t, err)
	rr, err := RecoverArtifacts(ctx, root, ArtifactTime(rehearsalAt7))
	artifactMust(t, err)
	if !reflect.DeepEqual(r.Selected, rr.Selected) || !reflect.DeepEqual(i.Selected, rr.Selected) ||
		!reflect.DeepEqual(r.History, rr.History) {
		t.Fatal("stable readback depended on the sources or re-ran a job")
	}
	historical := filepath.Join(workspace, "releases", r.History[0].ReleaseID, "index.html")
	artifactWrite(t, historical, "damaged older completed fixture")
	current, err := os.Readlink(filepath.Join(workspace, "current"))
	artifactMust(t, err)
	if _, err := RecoverArtifacts(ctx, root, ArtifactTime(rehearsalAt7)); !errors.Is(err, ErrReconcile) {
		t.Fatal("recovery admitted inconsistent historical provenance")
	}
	if after, err := os.Readlink(filepath.Join(workspace, "current")); err != nil || after != current {
		t.Fatal("historical proof refusal changed current")
	}
}

func TestArtifactRehearsalRefusesStaleInputsBeforeCreation(t *testing.T) {
	ctx := context.Background()
	root, e := fixedEx(t)
	p, err := PlanArtifacts(ctx, root, e)
	artifactMust(t, err)
	// Both old and candidate remain equivalent; their renewed evidence is
	// not the previously accepted incremental review.
	for _, d := range []string{"active", "candidate"} {
		artifactWrite(t, filepath.Join(e.Steps[0].Fixture, d, "package-lock.json"), "{}")
	}
	if _, err := RunArtifacts(ctx, root, e, artifactPermits(p)); !errors.Is(err, ErrArtifactReview) {
		t.Fatal("old plan authorized changed equivalent locks")
	}
	artifactAbsent(t, root)
	for _, d := range []string{"active", "candidate"} {
		artifactWrite(t, filepath.Join(e.Steps[0].Fixture, d, "package-lock.json"), "{\"lockfileVersion\":3}\n")
	}
	artifactWrite(t, filepath.Join(e.Steps[0].Bundle, "payload/assets/style.css"), "unreviewed content")
	if _, err := RunArtifacts(ctx, root, e, artifactPermits(p)); !errors.Is(err, ErrArtifactReview) {
		t.Fatal("mutated prepared artifact authorized rehearsal")
	}
	artifactAbsent(t, root)
}

func TestArtifactRehearsalPolicyStopsWithoutNewApproval(t *testing.T) {
	cases := []struct {
		name, rollout, from, to, want, phase string
		queued                               bool
	}{
		{"paused", "paused", "", "", "paused", "review", false},
		{"held_at_review", "enabled", rehearsalAt1, "", "frozen", "review", false},
		{"held_at_claim", "enabled", rehearsalAt3, "", "frozen", "run", true},
		{"skipped_window", "enabled", "2026-12-15T10:00:01.1Z", "2026-12-15T10:00:01.9Z", "stale_review", "submit", false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			root, e := fixedEx(t)
			e.Rollout = test.rollout
			if test.from != "" {
				e.Freeze = &ArtifactWindow{StartsAt: test.from}
				if test.to != "" {
					e.Freeze.EndsAt = &test.to
				}
			}
			p, err := PlanArtifacts(ctx, root, e)
			artifactMust(t, err)
			r, err := RunArtifacts(ctx, root, e, artifactPermits(p))
			artifactMust(t, err)
			if r.Selected != nil || len(r.Steps) != 1 || r.Steps[0].Phase != test.phase ||
				r.Steps[0].Result != test.want {
				t.Fatalf("policy did not halt exact sequence: %+v", r)
			}
			if test.queued {
				if len(r.History) != 1 || r.History[0].Status != jobqueue.Cancelled {
					t.Fatal("claim-time refusal did not cancel the original queued approval")
				}
			} else if len(r.History) != 0 {
				t.Fatal("refusal queued fresh work")
			}
			artifactAbsent(t, filepath.Join(root, "workspace/current"))
		})
	}
}

func TestArtifactRehearsalProcessChild(t *testing.T) {
	if os.Getenv("NOUST_ARTIFACT_TEST_CHILD") != "1" {
		return
	}
	b, err := os.ReadFile(os.Getenv("NOUST_ARTIFACT_TEST_SPEC"))
	artifactMust(t, err)
	var e ArtifactExercise
	artifactMust(t, json.Unmarshal(b, &e))
	r := os.Getenv("NOUST_ARTIFACT_TEST_ROOT")
	p := ArtifactPermits{Plan: os.Getenv("NOUST_ARTIFACT_TEST_APPROVAL"), Admit: true, RehearseSelection: true}
	stop := os.Getenv("NOUST_ARTIFACT_TEST_STOP")
	_, err = runArtifacts(context.Background(), r, e, p, func(job, phase string) {
		if job == "00000002" && phase == stop {
			os.Stdout.WriteString("at:" + stop + "\n")
			time.Sleep(time.Minute) // Parent kills this exact disposable child.
		}
	})
	t.Fatalf("child reached no interrupt point: %v", err)
}

func TestArtifactRehearsalRecoversOnlyRecordedProcessWork(t *testing.T) {
	for _, phase := range []string{"admitted", "switched", "accepted"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			root, e := fixedEx(t)
			p, err := PlanArtifacts(ctx, root, e)
			artifactMust(t, err)
			path := filepath.Join(filepath.Dir(root), "child-spec.json")
			raw, err := json.Marshal(e)
			artifactMust(t, err)
			artifactWrite(t, path, string(raw))
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestArtifactRehearsalProcessChild$")
			cmd.Env = append(os.Environ(), "NOUST_ARTIFACT_TEST_CHILD=1", "NOUST_ARTIFACT_TEST_SPEC="+path,
				"NOUST_ARTIFACT_TEST_ROOT="+root, "NOUST_ARTIFACT_TEST_APPROVAL="+p.Review,
				"NOUST_ARTIFACT_TEST_STOP="+phase)
			out, err := cmd.StdoutPipe()
			artifactMust(t, err)
			artifactMust(t, cmd.Start())
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			sc := bufio.NewScanner(out)
			if !sc.Scan() || sc.Text() != "at:"+phase {
				t.Fatalf("child did not reach exact recorded %s state: %s", phase, sc.Text())
			}
			artifactMust(t, cmd.Process.Kill())
			if err := cmd.Wait(); err == nil {
				t.Fatal("child was not actually interrupted")
			}
			if _, err := RecoverArtifacts(ctx, root, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, ErrArtifactInput) {
				t.Fatal("invalid read-back observation entered recovery")
			}
			if _, err := InspectArtifacts(ctx, root, ArtifactTime(rehearsalAt7)); !errors.Is(err, ErrReconcile) {
				t.Fatalf("tentative result was exposed before recovery: %v", err)
			}
			for i, step := range e.Steps {
				for _, path := range []string{step.Fixture, step.Bundle, filepath.Join(root, sampleName(i))} {
					dest := filepath.Join(filepath.Dir(root), "removed-"+filepath.Base(path))
					artifactMust(t, os.Rename(path, dest))
				}
			}
			recovered, err := RecoverArtifacts(ctx, root, ArtifactTime(rehearsalAt7))
			artifactMust(t, err)
			from := 0
			if phase == "accepted" {
				from = 1
			}
			if recovered.Selected == nil || len(recovered.History) != 2 ||
				recovered.Selected.Current != recovered.History[from].ReleaseID ||
				!proofPins(*recovered.Selected, p.Steps[from].Content) || len(recovered.Steps) != 0 {
				t.Fatalf("recovery created a fresh step or selected the wrong stage: %+v", recovered)
			}
			if (recovered.History[1].Status == jobqueue.Completed) != (phase == "accepted") {
				t.Fatal("recovery did not respect the recorded acceptance boundary")
			}
			repeated, err := RecoverArtifacts(ctx, root, ArtifactTime(rehearsalAt7))
			artifactMust(t, err)
			if !reflect.DeepEqual(recovered, repeated) {
				t.Fatal("recovery was not idempotent")
			}
		})
	}
}

func TestArtifactRehearsalOutOfPlanSlotIsNotSettled(t *testing.T) {
	ctx := context.Background()
	root, e := fixedEx(t)
	e.Steps = e.Steps[:1]
	p, err := PlanArtifacts(ctx, root, e)
	artifactMust(t, err)
	if _, err := RunArtifacts(ctx, root, e, artifactPermits(p)); err != nil {
		t.Fatal(err)
	}
	// Simulate a different trusted caller entering the SAME synthetic pair
	// directly, not through the result-bound command. Its internal held
	// approval is valid for that pair, but not for the outer one-step plan.
	r, err := openArtifactRoot(root)
	artifactMust(t, err)
	f, err := r.fixture()
	artifactMust(t, err)
	clock := func() time.Time { return ArtifactTime(rehearsalAt7) }
	s, err := OpenTimed(ctx, f, clock)
	artifactMust(t, err)
	a := p.Steps[0].Content
	stage, err := s.StagePinned(ctx, release.Source{Dir: filepath.Join(root, sampleName(0))}, a.TreeSHA256, a.IndexSHA256)
	artifactMust(t, err)
	review, err := s.Review(ctx, "00000002", stage)
	artifactMust(t, err)
	i := review.Intent()
	_, err = s.Submit(ctx, review, TimedAdmission{Approved: true, Intent: i})
	artifactMust(t, err)
	claim, err := s.q.ClaimReviewed(ctx, i.Revision)
	artifactMust(t, err)
	pins := jobqueue.SwitchPins{Before: i.Before, BeforeTree: i.BeforeTree, BeforeIndex: i.BeforeIndex,
		TargetTree: i.TargetTree, TargetIndex: i.TargetIndex}
	slot, err := s.q.BeginPairedReviewed(ctx, claim, i.Request, pins, i.Revision)
	artifactMust(t, err)
	artifactMust(t, s.Close())
	r.close()

	if _, err := RecoverArtifacts(ctx, root, ArtifactTime(rehearsalAt7)); !errors.Is(err, ErrReconcile) {
		t.Fatal("a coherent but unreviewed slot was admitted to reconciliation")
	}
	r, err = openArtifactRoot(root)
	artifactMust(t, err)
	defer r.close()
	q, err := jobqueue.OpenTimedPairedPinned(ctx, f.Ledger, f.Owner, f.Domain, clock, f.timedParent)
	artifactMust(t, err)
	defer q.Close()
	after, ok, err := q.Attempt(ctx)
	artifactMust(t, err)
	if !ok || after.Tag != slot.Tag || after.Verdict != jobqueue.Running {
		t.Fatal("the out-of-plan attempt was mutated before refusal")
	}
}

func TestArtifactRehearsalAlreadyQueuedDoesNotRereadDetachedSource(t *testing.T) {
	ctx := context.Background()
	root, e := fixedEx(t)
	e.Steps = e.Steps[:1]
	p, err := PlanArtifacts(ctx, root, e)
	artifactMust(t, err)
	r, err := runArtifacts(ctx, root, e, artifactPermits(p), func(job, phase string) {
		if job == "00000001" && phase == "admitted" {
			artifactWrite(t, filepath.Join(root, sampleName(0), "index.html"), "unreviewed detached bytes")
		}
	})
	artifactMust(t, err)
	if r.Selected == nil || !proofPins(*r.Selected, p.Steps[0].Content) {
		t.Fatal("activation reacquired mutable detached source")
	}
	before, err := os.ReadFile(filepath.Join(e.Steps[0].Bundle, "payload/index.html"))
	artifactMust(t, err)
	after, err := os.ReadFile(filepath.Join(root, "workspace", "releases", r.Selected.Current, "index.html"))
	artifactMust(t, err)
	if string(before) != string(after) {
		t.Fatal("unreviewed source edit reached the guarded selection")
	}
}
