// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

type reuseSample struct {
	root, bundle, stage, active, candidate, facts, aStamp, aLock, bLock, theme string
}

const sampleLock = "fixture-lock: 1\n"
const sampleFacts = "{\"node\":\"v22.7.0\",\"pnpm\":\"9.9.1\"}\n"

func setupReuse(t *testing.T) reuseSample {
	t.Helper()
	src, bundle := fixturePaths(t)
	base := filepath.Dir(src)
	f := reuseSample{
		root: filepath.Join(base, "noust-static-reuse-test"), bundle: bundle,
		stage: filepath.Join(base, "noust-static-stage-test"),
	}
	must(t, os.Mkdir(f.root, 0700))
	f.candidate = filepath.Join(f.root, "candidate")
	must(t, os.Rename(src, f.candidate))
	must(t, os.WriteFile(filepath.Join(f.candidate, "noust.yaml"),
		[]byte("build:\n  base_directory: apps/web\n  publish_directory: dist\n  cache: true\n"), 0600))
	f.active = filepath.Join(f.root, "active")
	f.aLock = filepath.Join(f.active, "apps/web/pnpm-lock.yaml")
	f.bLock = filepath.Join(f.candidate, "apps/web/pnpm-lock.yaml")
	f.aStamp = filepath.Join(f.active, "apps/web/node_modules/.noust-runtime.json")
	f.theme = filepath.Join(f.candidate, "apps/web/dist/assets/theme.css")
	f.facts = filepath.Join(f.root, "runtime.json")
	must(t, os.MkdirAll(filepath.Dir(f.aStamp), 0700))
	must(t, os.WriteFile(f.aLock, []byte(sampleLock), 0600))
	must(t, os.WriteFile(f.bLock, []byte(sampleLock), 0600))
	must(t, os.WriteFile(f.facts, []byte(sampleFacts), 0600))
	must(t, os.WriteFile(f.aStamp, []byte(sampleFacts), 0600))
	must(t, os.WriteFile(filepath.Join(f.active, "apps/web/node_modules/not-for-copying.txt"), []byte("synthetic dependency, not public"), 0600))
	return f
}

func reuseCall[T any](t *testing.T, status int, in string, cmd ...string) T {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := run(bg, cmd, strings.NewReader(in), &out, &stderr); code != status {
		t.Fatalf("expected %d, got %d: %s", status, code, stderr.String())
	}
	var got T
	if status == 0 {
		if stderr.Len() != 0 || strings.Contains(out.String(), "/tmp/") ||
			strings.Contains(out.String(), "22.7.0") || strings.Contains(out.String(), "9.9.1") {
			t.Fatal("successful result exposed a path, raw version or stderr")
		}
		must(t, json.Unmarshal(out.Bytes(), &got))
	} else if out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "/tmp/") {
		t.Fatal("refusal emitted partial output or input path")
	}
	return got
}

func (f reuseSample) prepare(t *testing.T) staticbuild.Plan {
	t.Helper()
	p := call(t, 0, "", "plan", "--root", f.candidate)
	call(t, 0, "", "prepare", "--root", f.candidate, "--expect", p.ReviewSHA256, "--output", f.bundle)
	return p
}

func (f reuseSample) command(mode, build string) []string {
	a := []string{mode, "--root", f.root}
	if build != "" {
		a = append(a, "--bundle", f.bundle, "--build-expect", build)
	}
	return a
}

func (f reuseSample) stageCommand(build, reuse string) []string {
	return append(f.command("reuse-stage", build), "--output", f.stage, "--expect", reuse)
}

func (f reuseSample) verifyCommand(reuse string) []string {
	return []string{"verify-stage", "--root", f.stage, "--expect", reuse}
}

func TestNativeReuseToNonServingStage(t *testing.T) {
	f := setupReuse(t)
	need := reuseCall[staticbuild.ReuseDecision](t, 0, "", f.command("reuse-plan", "")...)
	if need.Status != staticbuild.ReuseReview || need.Reason != "review_current_build_output" ||
		!slices.Equal(need.DependencyDirs, []string{"node_modules"}) || !staticbuild.ValidDigest(need.BuildReviewSHA256) {
		t.Fatalf("expected detached evidence awaiting prepared artifact: %+v", need)
	}
	p := f.prepare(t)
	args := f.command("reuse-plan", p.ReviewSHA256)
	decision := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if decision.Status != staticbuild.ReuseStageable || decision.BuildReviewSHA256 != p.ReviewSHA256 ||
		decision.Artifact == nil || *decision.Artifact != *p.Artifact ||
		!staticbuild.ValidDigest(decision.EvidenceSHA256) || decision.ReviewSHA256 == p.ReviewSHA256 {
		t.Fatal("stageable decision did not retain both exact pins")
	}
	stageArgs := f.stageCommand(p.ReviewSHA256, decision.ReviewSHA256)
	verifyArgs := f.verifyCommand(decision.ReviewSHA256)
	stage := reuseCall[staticbuild.StagedReuse](t, 0, "", stageArgs...)
	if !release.ValidCheckPins(stage.StageID, stage.Decision.Artifact.TreeSHA256, stage.Decision.Artifact.IndexSHA256) ||
		stage.Decision.ReviewSHA256 != decision.ReviewSHA256 ||
		!staticbuild.ValidDigest(stage.RootSHA256) || !staticbuild.ValidDigest(stage.WorkspaceSHA256) {
		t.Fatal("stage omitted exact detached provenance")
	}
	workspace := filepath.Join(f.stage, "release")
	path := filepath.Join(workspace, "releases", stage.StageID)
	for _, rel := range []string{"index.html", "assets/theme.css"} {
		a, aerr := os.ReadFile(filepath.Join(f.bundle, "payload", rel))
		b, berr := os.ReadFile(filepath.Join(path, rel))
		must(t, aerr)
		must(t, berr)
		if !bytes.Equal(a, b) {
			t.Fatal("stage differs from the prepared bundle")
		}
	}
	absent(t, filepath.Join(path, "node_modules"))
	absent(t, filepath.Join(path, "pnpm-lock.yaml"))
	absent(t, filepath.Join(workspace, "current"))
	served, err := os.ReadDir(filepath.Join(workspace, "served"))
	must(t, err)
	if len(served) != 0 {
		t.Fatal("staging made a served release")
	}
	w := release.PrivateWorkspace{Root: workspace}
	if _, err := w.Inspect(bg); !errors.Is(err, release.ErrWorkspace) {
		t.Fatal("established release opener adopted the foreign stage profile")
	}
	if _, err := w.ActivateReviewed(bg, release.StageReceipt{}); !errors.Is(err, release.ErrWorkspace) {
		t.Fatal("ordinary activation entered the stage-only profile")
	}
	reuseCall[staticbuild.StagedReuse](t, 1, "", stageArgs...) // cannot adopt existing root
	reuseCall[staticbuild.StagedReuse](t, 1, "", f.verifyCommand(p.ReviewSHA256)...)

	// A byte-identical copy of the inner store has a different inode,
	// even if all checkpoint bytes, the marker key and ID are the same.
	replacement := filepath.Join(filepath.Dir(f.stage), "release-original")
	must(t, os.Rename(workspace, replacement))
	must(t, fs.WalkDir(os.DirFS(replacement), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(workspace, rel)
		if d.IsDir() {
			return os.Mkdir(dst, 0700)
		}
		raw, err := os.ReadFile(filepath.Join(replacement, rel))
		if err != nil {
			return err
		}
		return os.WriteFile(dst, raw, 0600)
	}))
	reuseCall[staticbuild.StagedReuse](t, 1, "", verifyArgs...)
	must(t, os.Rename(workspace, filepath.Join(filepath.Dir(f.stage), "release-clone")))
	must(t, os.Rename(replacement, workspace))
	reuseCall[staticbuild.StagedReuse](t, 0, "", verifyArgs...)

	must(t, os.Rename(f.root, f.root+"-removed"))
	must(t, os.Rename(f.bundle, f.bundle+"-removed"))
	got := reuseCall[staticbuild.StagedReuse](t, 0, "", verifyArgs...)
	if got.StageID != stage.StageID || got.Decision.ReviewSHA256 != decision.ReviewSHA256 {
		t.Fatal("readback depended on removed source trees")
	}
	must(t, os.Rename(f.stage, f.stage+"-moved"))
	reuseCall[staticbuild.StagedReuse](t, 1, "", "verify-stage", "--root", f.stage+"-moved", "--expect", decision.ReviewSHA256)
	must(t, os.Rename(f.stage+"-moved", f.stage))

	receipt := filepath.Join(f.stage, "review.json")
	canonical, err := os.ReadFile(receipt)
	must(t, err)
	must(t, os.WriteFile(receipt, append(bytes.Clone(canonical), ' '), 0600))
	reuseCall[staticbuild.StagedReuse](t, 1, "", verifyArgs...)
	must(t, os.WriteFile(receipt, canonical, 0600))
	reuseCall[staticbuild.StagedReuse](t, 0, "", verifyArgs...)
	must(t, os.WriteFile(filepath.Join(path, "assets/theme.css"), []byte("corrupted private sample"), 0600))
	reuseCall[staticbuild.StagedReuse](t, 1, "", verifyArgs...)
	absent(t, filepath.Join(workspace, "current"))
}

func TestNativeReuseStaleEvidenceRefusesBeforeStage(t *testing.T) {
	f := setupReuse(t)
	p := f.prepare(t)
	args := f.command("reuse-plan", p.ReviewSHA256)
	approved := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	stage := f.stageCommand(p.ReviewSHA256, approved.ReviewSHA256)
	before, err := os.ReadFile(f.theme)
	must(t, err)
	bundleTheme := filepath.Join(f.bundle, "payload/assets/theme.css")
	for _, tc := range []struct {
		name, file, value, original, status, reason string
	}{
		{"runtime changed", f.facts, `{"node":"v22.7.0","pnpm":"9.9.2"}`, sampleFacts, staticbuild.ReuseRebuild, "runtime_stamp_changed"},
		{"runtime observation was reissued", f.facts, strings.TrimSpace(sampleFacts), sampleFacts, staticbuild.ReuseStageable, "verified_incremental_sample"},
		{"stamp changed", f.aStamp, `{"node":"v22.8.0","pnpm":"9.9.1"}`, sampleFacts, staticbuild.ReuseRebuild, "runtime_stamp_changed"},
		{"one lock changed", f.bLock, sampleLock + "#different", sampleLock, staticbuild.ReuseRebuild, "lockfiles_changed"},
		{"source output changed", f.theme, "changed candidate", string(before), staticbuild.ReuseReview, "review_current_build_output"},
		{"bundle payload changed", bundleTheme, "changed prepared sample", string(before), staticbuild.ReuseReview, "prepared_artifact_did_not_verify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must(t, os.WriteFile(tc.file, []byte(tc.value), 0600))
			next := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
			if next.Status != tc.status || next.Reason != tc.reason || next.ReviewSHA256 == approved.ReviewSHA256 {
				t.Fatalf("under-specified or wrong invalidation: %+v", next)
			}
			reuseCall[staticbuild.StagedReuse](t, 1, "", stage...)
			absent(t, f.stage)
			must(t, os.WriteFile(tc.file, []byte(tc.original), 0600))
		})
	}

	for _, lock := range []string{f.aLock, f.bLock} {
		must(t, os.WriteFile(lock, []byte(sampleLock+"new but equal"), 0600))
	}
	newPlan := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if newPlan.Status != staticbuild.ReuseStageable || newPlan.ReviewSHA256 == approved.ReviewSHA256 ||
		newPlan.BuildReviewSHA256 != approved.BuildReviewSHA256 {
		t.Fatal("two changed but matching locks did not require a new exact reuse decision")
	}
	reuseCall[staticbuild.StagedReuse](t, 1, "", stage...)
	absent(t, f.stage)
	reuseCall[staticbuild.StagedReuse](t, 0, "", f.stageCommand(p.ReviewSHA256, newPlan.ReviewSHA256)...)
}

func TestNativeReuseCleanExternalAndUnsafeInputs(t *testing.T) {
	f := setupReuse(t)
	p := f.prepare(t)
	args := f.command("reuse-plan", p.ReviewSHA256)
	d := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	reuseCall[staticbuild.ReuseDecision](t, 2, "", append(slices.Clone(args), "--no-cache", "--no-cache")...)
	reuseCall[staticbuild.ReuseDecision](t, 2, "", append(slices.Clone(args), "--no-cache=false")...)
	reuseCall[staticbuild.ReuseDecision](t, 2, "", "reuse-plan", "--root", f.root, "--bundle", f.bundle)
	reuseCall[staticbuild.StagedReuse](t, 1, "", append(f.stageCommand(p.ReviewSHA256, d.ReviewSHA256), "--no-cache")...)
	absent(t, f.stage)

	// A prohibited active record must not be needed just to say "clean".
	must(t, os.Rename(f.active, f.active+"-old"))
	must(t, os.Symlink(f.active+"-old", f.active))
	clean := reuseCall[staticbuild.ReuseDecision](t, 0, "", append(slices.Clone(args), "--no-cache")...)
	operator := "build:\n  base_directory: apps/web\n  publish_directory: dist\n  cache: false\n"
	disabled := reuseCall[staticbuild.ReuseDecision](t, 0, operator, append(slices.Clone(args), "--operator", "-")...)
	if clean.Reason != "no_cache_requested" || disabled.Reason != "build_cache_disabled" ||
		clean.Status != staticbuild.ReuseRebuild || disabled.Status != staticbuild.ReuseRebuild ||
		clean.EvidenceSHA256 != "" || disabled.EvidenceSHA256 != "" {
		t.Fatal("clean path consulted incremental evidence")
	}
	unsafe := reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if unsafe.Reason != "unsafe_active_sample" {
		t.Fatal("active link was followed")
	}
	must(t, os.Remove(f.active))
	must(t, os.Rename(f.active+"-old", f.active))
	must(t, os.Chmod(f.facts, 0644))
	unsafe = reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if unsafe.Reason != "invalid_runtime_facts" {
		t.Fatal("non-private runtime observations were accepted")
	}
	must(t, os.Chmod(f.facts, 0600))

	link := filepath.Join(filepath.Dir(f.root), "lock-hardlink")
	must(t, os.Link(f.bLock, link))
	unsafe = reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if unsafe.Reason != "unsafe_lock_metadata" {
		t.Fatal("hardlinked metadata was followed")
	}
	must(t, os.Remove(link))

	operator = "build:\n  base_directory: apps/web\n  publish_directory: dist\n  build: fixture-command-that-cannot-run\n  runtime: node@22\n"
	external := reuseCall[staticbuild.ReuseDecision](t, 0, operator, append(slices.Clone(args), "--operator", "-")...)
	if external.Status != staticbuild.ReuseExternal || external.Reason != "build_or_runtime_steps_not_executed" ||
		external.Artifact != nil {
		t.Fatal("external build fell through to a reviewed stale artifact")
	}
	reuseCall[staticbuild.StagedReuse](t, 1, operator, append(f.stageCommand(p.ReviewSHA256, d.ReviewSHA256), "--operator", "-")...)
	absent(t, f.stage)

	leak := filepath.Join(f.candidate, "apps/web/dist", "package.json")
	must(t, os.WriteFile(leak, []byte("{}"), 0600))
	external = reuseCall[staticbuild.ReuseDecision](t, 0, "", args...)
	if external.Status != staticbuild.ReuseExternal || external.Reason != "expected_separate_public_output" {
		t.Fatal("a package declaration was permitted in staged public output")
	}
	must(t, os.Remove(leak))
	must(t, os.Mkdir(f.stage, 0700))
	reuseCall[staticbuild.StagedReuse](t, 1, "", f.stageCommand(p.ReviewSHA256, d.ReviewSHA256)...)
	fi, err := os.ReadDir(f.stage)
	must(t, err)
	if len(fi) != 0 {
		t.Fatal("reused a preexisting stage root")
	}
}
