// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

const (
	ArtifactSchema = "noust-artifact-fixture/v1"
	artifactDomain = "artifact.rehearsal.test"
	maxArtifactRun = 2
)

var (
	ErrArtifactInput  = errors.New("invalid detached artifact exercise or explicit UTC clock")
	ErrArtifactReview = errors.New("artifact rehearsal review is stale, incomplete or refused")
	artifactName      = regexp.MustCompile(`^noust-artifact-fixture-[a-z0-9][a-z0-9-]{0,31}$`)
	artifactClock     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?Z$`)
)

type ArtifactClocks struct {
	ReviewAt string `json:"review_at"`
	SubmitAt string `json:"submit_at"`
	RunAt    string `json:"run_at"`
}

type ArtifactWindow struct {
	StartsAt string  `json:"starts_at"`
	EndsAt   *string `json:"ends_at"`
}

type ArtifactStep struct {
	Fixture     string `json:"fixture"`
	Bundle      string `json:"bundle"`
	BuildReview string `json:"build_review_sha256"`
	ReuseReview string `json:"reuse_review_sha256"`
	ArtifactClocks
}

type ArtifactExercise struct {
	Schema  string          `json:"schema"`
	Start   string          `json:"start"`
	Rollout string          `json:"rollout"`
	Freeze  *ArtifactWindow `json:"server_freeze"`
	Steps   []ArtifactStep  `json:"steps"`
}

type ReviewedArtifactStep struct {
	JobID       string               `json:"job_id"`
	BuildReview string               `json:"build_review_sha256"`
	ReuseReview string               `json:"reuse_review_sha256"`
	Evidence    string               `json:"evidence_sha256"`
	Content     staticbuild.Artifact `json:"artifact"`
	ArtifactClocks
}

type ArtifactPlan struct {
	Schema      string                 `json:"schema"`
	Destination string                 `json:"destination_sha256"`
	Start       string                 `json:"start"`
	Rollout     string                 `json:"rollout"`
	Freeze      *ArtifactWindow        `json:"server_freeze"`
	Steps       []ReviewedArtifactStep `json:"steps"`
	Review      string                 `json:"plan_sha256"`
}

func ArtifactTime(raw string) time.Time {
	if !artifactClock.MatchString(raw) {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.UnixMicro() <= 0 {
		return time.Time{}
	}
	return at.UTC()
}

func artifactDigest(domain string, body []byte) string {
	d := sha256.New()
	d.Write([]byte(domain + "\x00"))
	d.Write(body)
	return hex.EncodeToString(d.Sum(nil))
}

func (p ArtifactPlan) digest() string {
	p.Review = ""
	b, _ := json.Marshal(p)
	return artifactDigest("noust/artifact-rehearsal-plan/v1", b)
}

func sequence(raw, rollout string, window *ArtifactWindow, steps []ArtifactClocks) (jobqueue.TimedSnapshot, error) {
	state := jobqueue.TimedSnapshot{Domain: artifactDomain, Target: jobqueue.PrimarySite,
		Trigger: jobqueue.AutomaticTrigger, Rollout: jobqueue.RolloutState(rollout), Rows: []freezeschedule.Row{}}
	start := ArtifactTime(raw)
	if start.IsZero() || len(steps) == 0 || len(steps) > maxArtifactRun {
		return state, ErrArtifactInput
	}
	if window != nil {
		r := freezeschedule.Row{ID: 1, StartsAt: ArtifactTime(window.StartsAt)}
		if r.StartsAt.IsZero() {
			return state, ErrArtifactInput
		}
		if window.EndsAt != nil {
			end := ArtifactTime(*window.EndsAt)
			if end.IsZero() || end.Before(r.StartsAt) {
				return state, ErrArtifactInput
			}
			r.EndsAt = &end
		}
		state.Rows = append(state.Rows, r)
	}
	if err := state.Validate(); err != nil {
		return state, ErrArtifactInput
	}
	for _, step := range steps {
		r, s, a := ArtifactTime(step.ReviewAt), ArtifactTime(step.SubmitAt), ArtifactTime(step.RunAt)
		if r.IsZero() || s.IsZero() || a.IsZero() || r.Before(start) || s.Before(r) || a.Before(s) {
			return state, ErrArtifactInput
		}
		start = a
	}
	return state, nil
}

func jobID(i int) string { return fmt.Sprintf("%08x", i+1) }

func (p ArtifactPlan) validate() (jobqueue.TimedSnapshot, error) {
	if p.Schema != ArtifactSchema || !staticbuild.ValidDigest(p.Destination) || !staticbuild.ValidDigest(p.Review) ||
		len(p.Steps) == 0 || len(p.Steps) > maxArtifactRun || p.digest() != p.Review {
		return jobqueue.TimedSnapshot{}, ErrArtifactReview
	}
	var clocks []ArtifactClocks
	tree := map[string]bool{}
	for i, r := range p.Steps {
		a := r.Content
		if r.JobID != jobID(i) || !staticbuild.ValidDigest(r.BuildReview) || !staticbuild.ValidDigest(r.ReuseReview) ||
			!staticbuild.ValidDigest(r.Evidence) || !staticbuild.ValidDigest(a.TreeSHA256) ||
			!staticbuild.ValidDigest(a.IndexSHA256) || tree[a.TreeSHA256] ||
			a.Bytes < 1 || a.Bytes > staticbuild.RehearsalPayloadMax || a.Files < 1 || a.Files > 128 {
			return jobqueue.TimedSnapshot{}, ErrArtifactReview
		}
		tree[a.TreeSHA256] = true
		clocks = append(clocks, r.ArtifactClocks)
	}
	return sequence(p.Start, p.Rollout, p.Freeze, clocks)
}

func separated(a, b string) bool {
	return a != "" && b != "" && !strings.HasPrefix(a+"/", b+"/") && !strings.HasPrefix(b+"/", a+"/")
}

func noRehearsalAncestor(name string) bool {
	for dir := filepath.Dir(name); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		for _, prefix := range []string{"noust-artifact-fixture-", "noust-deploy-fixture-"} {
			if strings.HasPrefix(filepath.Base(dir), prefix) {
				return false
			}
		}
	}
	return true
}

func artifactTarget(root string) bool {
	if len(root) > 1024 || !strings.HasPrefix(root, "/tmp/") || filepath.Clean(root) != root ||
		!artifactName.MatchString(filepath.Base(root)) || !noRehearsalAncestor(root) || !outsideSealedRoot(root) {
		return false
	}
	for dir := filepath.Dir(root); dir != "/"; dir = filepath.Dir(dir) {
		for _, prefix := range []string{"noust-static-artifact-", "noust-static-reuse-", "noust-static-stage-"} {
			if strings.HasPrefix(filepath.Base(dir), prefix) {
				return false
			}
		}
	}
	return true
}

func destination(parent *os.File, root string) (string, error) {
	i, err := parent.Stat()
	if err != nil || !i.IsDir() {
		return "", ErrFixture
	}
	s := i.Sys().(*syscall.Stat_t)
	return artifactDigest("noust/artifact-rehearsal-destination/v1", []byte(fmt.Sprintf("%d:%d:%d\x00%s",
		s.Uid, s.Dev, s.Ino, root))), nil
}

type capturedExercise struct {
	parent   *os.File
	plan     ArtifactPlan
	policy   jobqueue.TimedSnapshot
	payloads []*staticbuild.RehearsalPayload
}

func (c *capturedExercise) close() {
	for _, f := range c.payloads {
		f.Clear()
	}
	if c.parent != nil {
		c.parent.Close()
	}
}

// PlanArtifacts is read-only. Its digest is a comparison value for this
// exact scope, spec and content; it is not an admission/selection permit.
func PlanArtifacts(ctx context.Context, root string, ex ArtifactExercise) (ArtifactPlan, error) {
	p, err := captureExercise(ctx, root, ex)
	if err != nil {
		return ArtifactPlan{}, err
	}
	defer p.close()
	return p.plan, nil
}

func captureExercise(ctx context.Context, root string, ex ArtifactExercise) (*capturedExercise, error) {
	if ctx == nil || ctx.Err() != nil || !artifactTarget(root) || ex.Schema != ArtifactSchema {
		return nil, ErrArtifactInput
	}
	var clocks []ArtifactClocks
	if len(ex.Steps) == 0 || len(ex.Steps) > maxArtifactRun {
		return nil, ErrArtifactInput
	}
	for _, r := range ex.Steps {
		if !noRehearsalAncestor(r.Fixture) || !noRehearsalAncestor(r.Bundle) ||
			!separated(root, r.Fixture) || !separated(root, r.Bundle) ||
			!staticbuild.ValidDigest(r.BuildReview) || !staticbuild.ValidDigest(r.ReuseReview) {
			return nil, ErrArtifactInput
		}
		clocks = append(clocks, r.ArtifactClocks)
	}
	policy, err := sequence(ex.Start, ex.Rollout, ex.Freeze, clocks)
	if err != nil {
		return nil, err
	}
	parent, err := protectedpath.OpenParent(root)
	if err != nil {
		return nil, ErrFixture
	}
	c := &capturedExercise{parent: parent, policy: policy}
	keep := false
	defer func() {
		if !keep {
			c.close()
		}
	}()
	if _, err := os.Lstat(artifactChild(parent, filepath.Base(root))); !errors.Is(err, os.ErrNotExist) {
		return nil, ErrFixture
	}
	dest, err := destination(parent, root)
	if err != nil {
		return nil, err
	}
	p := ArtifactPlan{Schema: ArtifactSchema, Destination: dest, Start: ex.Start, Rollout: ex.Rollout, Freeze: ex.Freeze}
	for i, s := range ex.Steps {
		f, err := staticbuild.CaptureRehearsalPayload(ctx, staticbuild.ReuseInput{
			Root: s.Fixture, Bundle: s.Bundle, BuildReview: s.BuildReview,
		}, s.ReuseReview)
		if err != nil {
			return nil, ErrArtifactReview
		}
		c.payloads = append(c.payloads, f)
		d := f.Decision()
		p.Steps = append(p.Steps, ReviewedArtifactStep{
			JobID: jobID(i), BuildReview: d.BuildReviewSHA256, ReuseReview: d.ReviewSHA256,
			Evidence: d.EvidenceSHA256, Content: *d.Artifact, ArtifactClocks: s.ArtifactClocks,
		})
	}
	p.Review = p.digest()
	if _, err := p.validate(); err != nil {
		return nil, err
	}
	c.plan, keep = p, true
	return c, nil
}
