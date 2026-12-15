// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"encoding/json"
	"errors"
)

const ReuseVersion = "noust-static-reuse/v1"

const (
	ReuseStageable = "stageable"
	ReuseRebuild   = "rebuild_required"
	ReuseReview    = "artifact_review_required"
	ReuseExternal  = "external_steps_required"
)

var (
	ErrReuseFixture = errors.New("expected a detached private /tmp static reuse fixture")
	ErrReuseReview  = errors.New("reuse review is stale or refused; no stage was approved")
	ErrReuseStage   = errors.New("offline staging incomplete or unverifiable; use a fresh fixture root")
)

// ReuseInput describes a detached, synthetic fixture. Neither paths nor raw
// runtime version/lockfile/stamp data are written to a report. No runtime
// probe, cache installation or dependency copy is authorized by this value.
type ReuseInput struct {
	Root, Bundle, BuildReview string
	Operator                  []byte
	NoCache                   bool
}

// ReuseDecision is a content review, not an execution or activation grant.
// The dependency decision and the independently verified output are distinct.
type ReuseDecision struct {
	Schema            string    `json:"schema"`
	Status            string    `json:"status"`
	Reason            string    `json:"reason"`
	DependencyDirs    []string  `json:"dependency_directories,omitempty"`
	EvidenceSHA256    string    `json:"evidence_sha256,omitempty"`
	BuildReviewSHA256 string    `json:"build_review_sha256,omitempty"`
	Artifact          *Artifact `json:"artifact,omitempty"`
	ReviewSHA256      string    `json:"reuse_review_sha256"`
}

const handoffVersion = "noust-static-staged-reuse/v1"

// StagedReuse describes one verified unserved copy, in a format not opened
// by established release readers. It contains no mutable receipt or grant.
type StagedReuse struct {
	Schema          string        `json:"schema"`
	Decision        ReuseDecision `json:"decision"`
	StageID         string        `json:"stage_id"`
	WorkspaceSHA256 string        `json:"release_workspace_sha256"`
	RootSHA256      string        `json:"private_root_sha256"`
}

func (d ReuseDecision) review() ReuseDecision {
	d.ReviewSHA256 = ""
	raw, _ := json.Marshal(d)
	d.ReviewSHA256 = digest(append([]byte("noust/static-reuse-review/v1\x00"), raw...))
	return d
}
