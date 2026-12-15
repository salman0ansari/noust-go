// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

const (
	reusePrefix = "noust-static-reuse-"
	stagePrefix = "noust-static-stage-"
	stageRecord = "review.json"
)

var (
	reuseRoot = regexp.MustCompile(`^noust-static-reuse-[a-z0-9][a-z0-9-]{0,39}$`)
	stageRoot = regexp.MustCompile(`^noust-static-stage-[a-z0-9][a-z0-9-]{0,39}$`)
)

func disjoint(a, b string) bool {
	return a != "" && b != "" && !strings.HasPrefix(a+"/", b+"/") && !strings.HasPrefix(b+"/", a+"/")
}

func isolatedName(name string, check *regexp.Regexp) bool {
	if !absolute(name) || !check.MatchString(filepath.Base(name)) {
		return false
	}
	for dir := filepath.Dir(name); dir != "/"; dir = filepath.Dir(dir) {
		v := filepath.Base(dir)
		for _, prefix := range []string{reusePrefix, stagePrefix, outputPrefix, "noust-deploy-fixture-"} {
			if strings.HasPrefix(v, prefix) {
				return false
			}
		}
	}
	return true
}

// PlanReuse checks the detached fixture, not an installed runtime. The
// caller can show a clean/rebuild/needs-review result without a bundle.
func PlanReuse(ctx context.Context, input ReuseInput) (ReuseDecision, error) {
	p, payload, err := observeReuse(ctx, input)
	if payload != nil {
		payload.Close()
	}
	return p, err
}

func observeReuse(ctx context.Context, input ReuseInput) (ReuseDecision, *os.File, error) {
	if ctx == nil || !isolatedName(input.Root, reuseRoot) ||
		(input.Bundle == "") != (input.BuildReview == "") ||
		input.Bundle != "" && (!isolatedName(input.Bundle, artifactRoot) ||
			!disjoint(input.Root, input.Bundle) || !ValidDigest(input.BuildReview)) {
		return ReuseDecision{}, nil, ErrReuseFixture
	}
	if err := ctx.Err(); err != nil {
		return ReuseDecision{}, nil, err
	}
	root, err := rootDirectory(input.Root)
	if err != nil {
		return ReuseDecision{}, nil, ErrReuseFixture
	}
	defer root.Close()
	if !unmanaged(root) {
		return ReuseDecision{}, nil, ErrReuseFixture
	}
	candidate, err := leaf(root, "candidate", true, true)
	if err != nil {
		return ReuseDecision{}, nil, ErrReuseFixture
	}
	defer candidate.Close()
	if !unmanaged(candidate) {
		return ReuseDecision{}, nil, ErrReuseFixture
	}
	cfg, document, raw, err := buildInputs(candidate, input.Operator)
	if err != nil {
		return ReuseDecision{}, nil, err
	}
	p := ReuseDecision{Schema: ReuseVersion}
	finish := func(status, reason string) (ReuseDecision, *os.File, error) {
		p.Status, p.Reason = status, reason
		return p.review(), nil, ctx.Err()
	}
	// A clean decision needs no active sample, package facts or payload.
	// Its answer is never an approval to reuse a later prepared artifact.
	if clean := cleanReason(cfg, input.NoCache); clean != "" {
		return finish(ReuseRebuild, clean)
	}
	project, err := reuseProject(candidate, cfg.Base)
	if err != nil {
		return ReuseDecision{}, nil, invalid("build.base_directory")
	}
	defer project.Close()
	e, reason := planDependencies(ctx, root, project, cfg, input.NoCache)
	if reason != "" {
		return finish(ReuseRebuild, reason)
	}
	p.EvidenceSHA256 = e.sha()
	for _, x := range e.Stamps {
		p.DependencyDirs = append(p.DependencyDirs, x.Directory)
	}
	build, sample, err := inspectAt(ctx, project, cfg, document, raw)
	if errors.Is(err, ErrArtifact) {
		return finish(ReuseExternal, "no_verified_prebuilt_output")
	}
	if err != nil {
		return ReuseDecision{}, nil, err
	}
	p.BuildReviewSHA256 = build.ReviewSHA256
	if build.Status != Ready {
		return finish(ReuseExternal, "build_or_runtime_steps_not_executed")
	}
	if build.Base == build.Output || !safeReuseOutput(sample) {
		return finish(ReuseExternal, "expected_separate_public_output")
	}
	p.Artifact = build.Artifact
	if input.Bundle == "" || input.BuildReview != build.ReviewSHA256 {
		return finish(ReuseReview, "review_current_build_output")
	}
	bundle, held, err := openVerified(ctx, input.Bundle, build.ReviewSHA256)
	if err != nil {
		return finish(ReuseReview, "prepared_artifact_did_not_verify")
	}
	if *bundle.Artifact != *build.Artifact || ctx.Err() != nil {
		held.Close()
		return finish(ReuseReview, "prepared_artifact_did_not_verify")
	}
	p.Status, p.Reason = ReuseStageable, "verified_incremental_sample"
	return p.review(), held, nil
}

// reuseProject rejects a protected identity at each exact base hop,
// without ever following a symlink or inspecting an unrelated path.
func reuseProject(root *os.File, base string) (*os.File, error) {
	at, err := leaf(root, ".", true, false)
	if err != nil || base == "" {
		return at, err
	}
	for _, name := range strings.Split(base, "/") {
		if !pathPart.MatchString(name) || strings.HasPrefix(name, ".") || name == "node_modules" || name == "venv" {
			at.Close()
			return nil, ErrReuseFixture
		}
		next, err := leaf(at, name, true, false)
		at.Close()
		if err != nil {
			return nil, err
		}
		if !unmanaged(next) {
			next.Close()
			return nil, ErrReuseFixture
		}
		at = next
	}
	return at, nil
}

func safeReuseOutput(c capture) bool {
	for _, item := range c.entries {
		name := strings.ToLower(path.Base(item.name))
		if name == "package.json" || name == "npm-shrinkwrap.json" || name == "noust.yaml" {
			return false
		}
		for _, lock := range lockfiles {
			if name == strings.ToLower(lock) {
				return false
			}
		}
	}
	return true
}

// StageReuse reverifies all of today's detached inputs and the prepared
// output before creating anything. Only the exact reviewed payload's held
// descriptor crosses into the new non-serving release profile.
func StageReuse(ctx context.Context, input ReuseInput, expected, target string) (StagedReuse, error) {
	if !ValidDigest(expected) || !isolatedName(target, stageRoot) ||
		!disjoint(input.Root, target) || !disjoint(input.Bundle, target) {
		return StagedReuse{}, ErrReuseReview
	}
	decision, payload, err := observeReuse(ctx, input)
	if err != nil {
		return StagedReuse{}, err
	}
	if payload == nil {
		return StagedReuse{}, ErrReuseReview
	}
	defer payload.Close()
	if decision.Status != ReuseStageable || decision.ReviewSHA256 != expected {
		return StagedReuse{}, ErrReuseReview
	}
	if err := ctx.Err(); err != nil {
		return StagedReuse{}, err
	}
	parent, err := protectedpath.OpenParent(target)
	if err != nil {
		return StagedReuse{}, ErrReuseStage
	}
	defer parent.Close()
	if os.Mkdir(child(parent, filepath.Base(target)), 0700) != nil {
		return StagedReuse{}, ErrReuseStage
	}
	root, err := leaf(parent, filepath.Base(target), true, true)
	if err != nil {
		return StagedReuse{}, ErrReuseStage
	}
	defer root.Close()
	if syscall.Flock(int(root.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return StagedReuse{}, ErrReuseStage
	}
	identity, err := stageIdentity(root, target)
	if err != nil {
		return StagedReuse{}, err
	}
	pin, err := release.StageBuildHandoff(ctx, root, payload, decision.Artifact.TreeSHA256, decision.Artifact.IndexSHA256)
	if err != nil || ctx.Err() != nil {
		return StagedReuse{}, ErrReuseStage
	}
	form := StagedReuse{Schema: handoffVersion, Decision: decision, StageID: pin.ID,
		WorkspaceSHA256: pin.WorkspaceSHA256, RootSHA256: identity}
	encoded, _ := json.Marshal(form)
	// Label the root complete last, after the independent release readback.
	// On partial I/O never adopt it, serve it, or retry at the same target.
	if v, err := stageIdentity(root, target); err != nil || v != identity ||
		writeNew(root, stageRecord, append(encoded, '\n')) != nil || root.Sync() != nil || parent.Sync() != nil {
		return StagedReuse{}, ErrReuseStage
	}
	return form, nil
}

func stageIdentity(root *os.File, target string) (string, error) {
	i, err := root.Stat()
	if err != nil || !modeOK(i, true, true) {
		return "", ErrReuseStage
	}
	named, err := os.Lstat(target)
	if err != nil || !os.SameFile(i, named) || !modeOK(named, true, true) {
		return "", ErrReuseStage
	}
	s := i.Sys().(*syscall.Stat_t)
	return digest([]byte(fmt.Sprintf("noust/static-handoff-root/v1\x00%s\x00%d:%d:%d", target, s.Uid, s.Dev, s.Ino))), nil
}

func acceptedReuse(p ReuseDecision, expected string) bool {
	if p.Schema != ReuseVersion || p.Status != ReuseStageable || p.Reason != "verified_incremental_sample" ||
		p.ReviewSHA256 != expected || p.review().ReviewSHA256 != expected ||
		!ValidDigest(p.EvidenceSHA256) || !ValidDigest(p.BuildReviewSHA256) ||
		p.Artifact == nil || p.Artifact.Bytes < 1 || p.Artifact.Bytes > maxBytes ||
		p.Artifact.Files < 1 || p.Artifact.Files > maxFiles ||
		!ValidDigest(p.Artifact.TreeSHA256) || !ValidDigest(p.Artifact.IndexSHA256) ||
		len(p.DependencyDirs) == 0 || len(p.DependencyDirs) > len(dependencyDirs) {
		return false
	}
	last := -1
	for _, name := range p.DependencyDirs {
		at := slices.Index(dependencyDirs[:], name)
		if at <= last {
			return false
		}
		last = at
	}
	return true
}

// VerifyStagedReuse reads only the self-contained, foreign-profile stage.
// It does not need or reopen the artifact, candidate, active or runtime facts.
func VerifyStagedReuse(ctx context.Context, target, expected string) (StagedReuse, error) {
	if ctx == nil || ctx.Err() != nil || !ValidDigest(expected) || !isolatedName(target, stageRoot) {
		return StagedReuse{}, ErrReuseReview
	}
	root, err := rootDirectory(target)
	if err != nil {
		return StagedReuse{}, ErrReuseStage
	}
	defer root.Close()
	if syscall.Flock(int(root.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return StagedReuse{}, ErrReuseStage
	}
	identity, err := stageIdentity(root, target)
	if err != nil {
		return StagedReuse{}, err
	}
	list, err := names(root, 2)
	if err != nil || len(list) != 2 {
		return StagedReuse{}, ErrReuseStage
	}
	raw, err := readBound(root, stageRecord, 4<<10, true)
	if err != nil {
		return StagedReuse{}, ErrReuseStage
	}
	var result StagedReuse
	if json.Unmarshal(raw, &result) != nil || result.Schema != handoffVersion ||
		result.RootSHA256 != identity || !acceptedReuse(result.Decision, expected) {
		return StagedReuse{}, ErrReuseReview
	}
	encoded, _ := json.Marshal(result)
	if !bytes.Equal(append(encoded, '\n'), raw) {
		return StagedReuse{}, ErrReuseReview
	}
	a := result.Decision.Artifact
	pin := release.BuildStagePin{ID: result.StageID, WorkspaceSHA256: result.WorkspaceSHA256}
	if release.VerifyBuildHandoff(ctx, root, pin, a.TreeSHA256, a.IndexSHA256) != nil {
		return StagedReuse{}, ErrReuseStage
	}
	if v, err := stageIdentity(root, target); err != nil || v != identity || ctx.Err() != nil {
		return StagedReuse{}, ErrReuseStage
	}
	return result, nil
}
