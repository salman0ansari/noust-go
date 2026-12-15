// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

// ArtifactPermits are two explicit local synthetic decisions scoped to one
// reviewed plan. No reusable authorization exists in a bundle or manifest.
type ArtifactPermits struct {
	Plan                     string
	Admit, RehearseSelection bool
}

type ArtifactResult struct {
	JobID  string          `json:"job_id"`
	Phase  string          `json:"phase"`
	Result string          `json:"result"`
	Status jobqueue.Status `json:"job_status,omitempty"`
}

type ArtifactReport struct {
	Schema      string                    `json:"schema"`
	FixtureOnly bool                      `json:"fixture_only"`
	Operation   string                    `json:"operation"`
	State       string                    `json:"state"`
	Plan        ArtifactPlan              `json:"plan"`
	Steps       []ArtifactResult          `json:"steps,omitempty"`
	Policy      jobqueue.TimedObservation `json:"policy"`
	Selected    *release.Proof            `json:"selected,omitempty"`
	History     []jobqueue.Job            `json:"history"`
}

func artifactReport(op string, p ArtifactPlan) ArtifactReport {
	return ArtifactReport{Schema: ArtifactSchema, FixtureOnly: true, Operation: op, State: "clean", Plan: p}
}

// RunArtifacts is a one-shot purely local rehearsal. Ordinary NRP5/NJQ5
// review, admission, claim, reservation, select, and recovery are used;
// no approval is restorable across sessions.
func RunArtifacts(ctx context.Context, root string, ex ArtifactExercise, permits ArtifactPermits) (ArtifactReport, error) {
	return runArtifacts(ctx, root, ex, permits, nil)
}

// observe is only supplied by in-package crash tests, never a CLI input.
func runArtifacts(ctx context.Context, root string, ex ArtifactExercise, permits ArtifactPermits,
	observe func(job, phase string)) (result ArtifactReport, err error) {
	if !permits.Admit || !permits.RehearseSelection || !staticbuild.ValidDigest(permits.Plan) {
		return result, ErrApproval
	}
	c, err := captureExercise(ctx, root, ex)
	if err != nil {
		return result, err
	}
	defer c.close()
	if c.plan.Review != permits.Plan || ctx.Err() != nil {
		return result, ErrArtifactReview
	}
	r, err := createArtifactRoot(root, c)
	if err != nil {
		return result, err
	}
	defer r.close()
	for n, payload := range c.payloads {
		if !r.named() || payload.Materialize(ctx, r.dir, sampleName(n)) != nil {
			return result, ErrFixture
		}
		payload.Clear()
	}
	f, err := r.fixture()
	if err != nil {
		return result, err
	}
	at := ArtifactTime(c.plan.Start)
	clock := func() time.Time { return at }
	if err := InitTimed(ctx, f, c.policy, clock); err != nil {
		return result, err
	}
	if err := r.publish(); err != nil {
		return result, err
	}

	var stepID string
	s, err := openTimed(ctx, f, clock, func(phase string) {
		if observe != nil {
			observe(stepID, phase)
		}
	})
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	result = artifactReport("run", r.plan)
	var before release.Proof
	for n, step := range r.plan.Steps {
		if !r.named() {
			return ArtifactReport{}, ErrReconcile
		}
		stepID = step.JobID
		hook := func(phase string) {
			if observe != nil {
				observe(stepID, phase)
			}
		}
		record, selected, err := executeReviewedArtifact(ctx, r, s, &at, n, step, before, hook)
		if err != nil {
			return ArtifactReport{}, err
		}
		result.Steps = append(result.Steps, record)
		if record.Result != "selected" {
			break // No automatic retry or substitution of the expected base.
		}
		before = selected
	}
	if err := result.fill(ctx, r, s, at); err != nil {
		return ArtifactReport{}, err
	}
	return result, nil
}

func executeReviewedArtifact(ctx context.Context, r *artifactRoot, s *TimedSession, at *time.Time, n int,
	step ReviewedArtifactStep, before release.Proof, observe func(string)) (ArtifactResult, release.Proof, error) {
	result := ArtifactResult{JobID: step.JobID, Phase: "review"}
	refused := func(err error) (ArtifactResult, release.Proof, error) {
		switch {
		case errors.Is(err, ErrReconcile):
			return ArtifactResult{}, release.Proof{}, err
		case errors.Is(err, jobqueue.ErrPolicyFrozen):
			result.Result = "frozen"
		case errors.Is(err, jobqueue.ErrPolicyPaused):
			result.Result = "paused"
		case errors.Is(err, jobqueue.ErrPolicyStale):
			result.Result = "stale_review"
		default:
			return ArtifactResult{}, release.Proof{}, err
		}
		return result, release.Proof{}, nil
	}
	*at = ArtifactTime(step.ReviewAt)
	src := release.Source{Dir: filepath.Join(r.name, sampleName(n))}
	staged, err := s.StagePinned(ctx, src, step.Content.TreeSHA256, step.Content.IndexSHA256)
	if err != nil {
		return ArtifactResult{}, release.Proof{}, err
	}
	a := staged.Artifact()
	if a.ExpectedCurrent != before.Current || a.SHA256 != step.Content.TreeSHA256 || a.IndexSHA256 != step.Content.IndexSHA256 {
		return ArtifactResult{}, release.Proof{}, ErrArtifactReview
	}
	review, err := s.Review(ctx, step.JobID, staged)
	if err != nil {
		return refused(err)
	}
	i := review.Intent()
	kind := jobqueue.Deploy
	if n != 0 {
		kind = jobqueue.Update
	}
	if !staticbuild.ValidDigest(i.ReviewID) || i.Revision <= 0 || i.Owner != s.f.Owner ||
		i.Request != (jobqueue.Request{ID: step.JobID, Type: kind, Domain: artifactDomain, ReleaseID: a.ID}) ||
		i.Before != before.Current || i.BeforeTree != before.SHA256 || i.BeforeIndex != before.IndexSHA256 ||
		i.TargetTree != step.Content.TreeSHA256 || i.TargetIndex != step.Content.IndexSHA256 || !r.named() {
		return ArtifactResult{}, release.Proof{}, ErrArtifactReview
	}

	result.Phase = "submit"
	*at = ArtifactTime(step.SubmitAt)
	job, err := s.Submit(ctx, review, TimedAdmission{Approved: true, Intent: i})
	if err != nil {
		return refused(err)
	}
	observe("admitted")
	if !r.named() {
		return ArtifactResult{}, release.Proof{}, ErrReconcile
	}

	result.Phase = "run"
	*at = ArtifactTime(step.RunAt)
	out, err := s.Run(ctx, TimedApproval{Approved: true, Intent: i})
	if err != nil {
		result.Status = out.Job.Status
		return refused(err)
	}
	if out.Job.Request != job.Request || out.Job.Status != jobqueue.Completed ||
		out.Proof.Current != a.ID || out.Proof.Previous != before.Current ||
		!proofPins(out.Proof, step.Content) {
		return ArtifactResult{}, release.Proof{}, ErrReconcile
	}
	result.Result, result.Status = "selected", out.Job.Status
	return result, out.Proof, nil
}

func proofPins(p release.Proof, a staticbuild.Artifact) bool {
	return p.SHA256 == a.TreeSHA256 && p.IndexSHA256 == a.IndexSHA256 &&
		p.Bytes == int64(a.Bytes) && p.IndexBytes > 0
}

func (r *ArtifactReport) fill(ctx context.Context, root *artifactRoot, s *TimedSession, at time.Time) error {
	if !root.named() {
		return ErrReconcile
	}
	policy, err := s.ObservePolicy(ctx, at)
	if err != nil {
		return err
	}
	p, err := s.Inspect(ctx)
	if err != nil {
		return err
	}
	rows, err := s.History(ctx, maxArtifactRun+1)
	if err != nil {
		return ErrReconcile
	}
	last, err := verifyArtifactRows(ctx, s.w, r.Plan, rows, false)
	if err != nil || !currentIsArtifact(p, r.Plan, rows, last) {
		return ErrReconcile
	}
	if last >= 0 {
		r.Selected = &p
	}
	r.Policy, r.History = policy, rows
	return nil
}

func verifyArtifactRows(ctx context.Context, w *release.PairLease, plan ArtifactPlan, rows []jobqueue.Job, pending bool) (int, error) {
	if len(rows) > len(plan.Steps) {
		return -1, ErrReconcile
	}
	slices.SortFunc(rows, func(a, b jobqueue.Job) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	last := -1
	ids := map[string]bool{}
	for i, job := range rows {
		step := plan.Steps[i]
		kind := jobqueue.Deploy
		if i != 0 {
			kind = jobqueue.Update
		}
		if job.ID != step.JobID || job.Type != kind || ids[job.ReleaseID] ||
			(i != 0 && rows[i-1].Status != jobqueue.Completed) ||
			w.VerifyTimedArtifactPin(ctx, job.ReleaseID, step.Content.TreeSHA256, step.Content.IndexSHA256) != nil {
			return -1, ErrReconcile
		}
		ids[job.ReleaseID] = true
		switch job.Status {
		case jobqueue.Completed:
			last = i
		case jobqueue.Failed, jobqueue.Cancelled:
		case jobqueue.Pending, jobqueue.Running:
			if !pending || i+1 != len(rows) {
				return -1, ErrReconcile
			}
		default:
			return -1, ErrReconcile
		}
	}
	return last, nil
}

func currentIsArtifact(current release.Proof, p ArtifactPlan, rows []jobqueue.Job, last int) bool {
	if last < 0 {
		return current.Current == ""
	}
	return current.Current == rows[last].ReleaseID && proofPins(current, p.Steps[last].Content)
}

func (r *artifactRoot) recoveryGuard(ctx context.Context, q *jobqueue.Queue, w *release.PairLease,
	slot jobqueue.PairedAttempt, occupied bool) error {
	if !r.named() {
		return ErrReconcile
	}
	rows, err := q.List(ctx, jobqueue.Filter{Domain: artifactDomain, Limit: maxArtifactRun + 1})
	if err != nil {
		return ErrReconcile
	}
	last, err := verifyArtifactRows(ctx, w, r.plan, rows, true)
	if err != nil {
		return err
	}
	if !occupied {
		p, err := w.Inspect(ctx)
		if err != nil || !currentIsArtifact(p, r.plan, rows, last) {
			return ErrReconcile
		}
		return nil
	}
	n := len(rows) - 1
	if n < 0 || rows[n].Request != slot.Request || rows[n].Status != slot.Verdict ||
		slot.Pins.TargetServed || slot.Pins.TargetTree != r.plan.Steps[n].Content.TreeSHA256 ||
		slot.Pins.TargetIndex != r.plan.Steps[n].Content.IndexSHA256 {
		return ErrReconcile
	}
	wantBefore, wantTree, wantIndex := "", "", ""
	if n != 0 {
		wantBefore = rows[n-1].ReleaseID
		wantTree, wantIndex = r.plan.Steps[n-1].Content.TreeSHA256, r.plan.Steps[n-1].Content.IndexSHA256
	}
	if slot.Pins.Before != wantBefore || slot.Pins.BeforeTree != wantTree || slot.Pins.BeforeIndex != wantIndex {
		return ErrReconcile
	}
	return nil
}

func InspectArtifacts(ctx context.Context, root string, at time.Time) (ArtifactReport, error) {
	return readArtifactRehearsal(ctx, root, at, false)
}

func RecoverArtifacts(ctx context.Context, root string, at time.Time) (ArtifactReport, error) {
	return readArtifactRehearsal(ctx, root, at, true)
}

func readArtifactRehearsal(ctx context.Context, root string, at time.Time, recover bool) (result ArtifactReport, err error) {
	at = at.UTC()
	if ctx == nil || ctx.Err() != nil || at.Year() < 1970 || at.Year() > 9999 ||
		at.UnixMicro() <= 0 || at.Nanosecond()%1000 != 0 {
		return result, ErrArtifactInput
	}
	r, err := openArtifactRoot(root)
	if err != nil {
		return result, err
	}
	defer r.close()
	f, err := r.fixture()
	if err != nil {
		return result, err
	}
	noFreshClock := func() time.Time { return time.Time{} }
	op := "inspect"
	if recover {
		op = "recover"
		s, err := openTimedChecked(ctx, f, noFreshClock, nil, true, r.recoveryGuard)
		if err != nil {
			return result, err
		}
		if err := s.Close(); err != nil {
			return result, err
		}
	}
	s, err := OpenTimed(ctx, f, noFreshClock)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	result = artifactReport(op, r.plan)
	if err := result.fill(ctx, r, s, at); err != nil {
		return ArtifactReport{}, err
	}
	return result, nil
}
