// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/deployguard"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

//go:embed testdata/rehearsal.json
var rehearsalJSON string

//go:embed testdata/paused.json
var pausedJSON string

//go:embed testdata/guard-golden.json
var pinnedPolicyJSON []byte

var bg = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privatePath(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("ordinary fixture identity required")
	}
	parent, err := os.MkdirTemp("/tmp", "noust-cli-test-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	return filepath.Join(parent, "noust-deploy-fixture-test")
}

func command(t *testing.T, code int, path, mode, value string) report {
	t.Helper()
	args := []string{mode, "--root", path, "--at", value}
	var stdin string
	if mode == "run" {
		args = []string{mode, "--root", path, "--input", "-"}
		stdin = value
	}
	var out, stderr bytes.Buffer
	if got := run(bg, args, strings.NewReader(stdin), &out, &stderr); got != code {
		t.Fatalf("got exit %d, want %d: %s", got, code, stderr.String())
	}
	var r report
	if code == 0 || code == 3 {
		if stderr.Len() != 0 || bytes.Contains(out.Bytes(), []byte(path)) {
			t.Fatal("successful or reported fixture leaked a raw local path or stderr")
		}
		must(t, json.Unmarshal(out.Bytes(), &r))
		if !r.FixtureOnly || r.Operation != mode || r.Schema != schema {
			t.Fatal("not a fixture report")
		}
	} else if out.Len() != 0 {
		t.Fatal("a refused command produced unverified stdout")
	}
	return r
}

func files(t *testing.T, path string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	must(t, filepath.WalkDir(path, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		name, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			snapshot[name] = "directory"
		case d.Type()&os.ModeSymlink != 0:
			snapshot[name], err = os.Readlink(p)
		default:
			var b []byte
			b, err = os.ReadFile(p)
			snapshot[name] = string(b)
		}
		return err
	}))
	return snapshot
}

func TestDeploymentFixtureCLIRehearsalAndPolicyOracle(t *testing.T) {
	var expected map[string][]map[string]deployguard.Decision
	must(t, json.Unmarshal(pinnedPolicyJSON, &expected))
	for name, input := range map[string]string{"rehearsal": rehearsalJSON, "paused": pausedJSON} {
		t.Run(name, func(t *testing.T) {
			path := privatePath(t)
			r := command(t, 0, path, "run", input)
			if r.State != cleanState || len(r.Steps) != len(expected[name]) {
				t.Fatal("missing complete script report")
			}
			for i, got := range r.Steps {
				if got.Policy == nil || got.At != got.Policy.At || !reflect.DeepEqual(got.Policy.Decision, expected[name][i][got.Phase]) {
					t.Fatalf("step %d disagreed with the pinned Python gate at %s", i, got.Phase)
				}
			}
			if name == "paused" {
				x := r.Steps[0]
				if r.Selected != nil || len(r.History) != 0 || x.Result != "paused" || x.Phase != "review" {
					t.Fatal("paused sample produced a selection or job")
				}
				return
			}
			for i, want := range []struct {
				result, phase string
				status        jobqueue.Status
			}{
				{"selected", "run", jobqueue.Completed},
				{"frozen", "review", ""},
				{"selected", "run", jobqueue.Completed},
				{"stale_review", "submit", ""},
				{"frozen", "run", jobqueue.Cancelled},
				{"selected", "run", jobqueue.Completed},
			} {
				got := r.Steps[i]
				if got.Result != want.result || got.Phase != want.phase || got.JobStatus != want.status ||
					(got.Selected != nil) != (want.result == "selected") {
					t.Fatalf("unexpected guarded path at step %d: %+v", i, got)
				}
			}
			first, second, last := r.Steps[0].Selected, r.Steps[2].Selected, r.Steps[5].Selected
			if first == nil || second == nil || last == nil || r.Selected == nil ||
				first.SHA256 != samples["alpha"].tree || second.SHA256 != samples["beta"].tree ||
				last.SHA256 != samples["alpha"].tree || first.Current == last.Current ||
				second.Previous != first.Current || last.Previous != second.Current || r.Selected.Current != last.Current ||
				len(r.History) != 4 || r.History[1].Status != jobqueue.Cancelled {
				t.Fatal("candidate pins or persisted history did not match the fixture path")
			}
			b, err := os.ReadFile(filepath.Join(path, "workspace", "current", "index.html"))
			must(t, err)
			if string(b) != samples["alpha"].html || r.Selected.IndexSHA256 != samples["alpha"].index {
				t.Fatal("current index is not the independently pinned sample")
			}
			before := files(t, path)
			observation := command(t, 0, path, "inspect", "2026-12-15T12:02:00Z")
			if observation.State != cleanState || observation.Selected.Current != last.Current ||
				observation.Policy.Decision.Kind != deployguard.Frozen || *observation.Policy.Decision.FreezeID != 7 {
				t.Fatal("explicit-time inspection did not distinguish current artifact and frozen policy")
			}
			command(t, 1, path, "run", input)
			childPath := filepath.Join(path, "noust-deploy-fixture-nested")
			command(t, 1, childPath, "run", pausedJSON)
			if !reflect.DeepEqual(before, files(t, path)) {
				t.Fatal("inspection or invalid root use changed the fixture")
			}
		})
	}
}

func TestDeploymentFixtureCLIRecoverNeverReplays(t *testing.T) {
	path := privatePath(t)
	first := command(t, 0, path, "run", rehearsalJSON)
	root, err := holdRoot(path, false)
	must(t, err)
	f, err := root.fixture()
	must(t, err)
	tick := parseTime("2026-12-15T12:16:00Z")
	s, err := staticjobs.OpenTimed(bg, f, func() time.Time { return tick })
	must(t, err)
	src, err := root.source("beta")
	must(t, err)
	want := samples["beta"]
	stage, err := s.StagePinned(bg, src, want.tree, want.index)
	must(t, err)
	rr, err := s.Review(bg, "00000007", stage)
	must(t, err)
	a := rr.Intent()
	pending, err := s.Submit(bg, rr, staticjobs.TimedAdmission{Approved: true, Intent: a})
	must(t, err)
	must(t, s.Close()) // leave one known interrupted pending job, no slot
	root.Close()
	dirty := files(t, path)
	refused := command(t, 3, path, "inspect", "2026-12-15T12:16:00Z")
	if refused.State != pendingState || refused.Selected != nil || refused.Policy != nil || !reflect.DeepEqual(dirty, files(t, path)) {
		t.Fatal("failed clean open changed dirty state or reported tentative selection")
	}
	out := command(t, 0, path, "recover", "2026-12-15T12:02:00Z")
	if out.State != cleanState || out.Selected == nil || out.Selected.Current != first.Selected.Current ||
		out.Policy.Decision.Kind != deployguard.Frozen {
		t.Fatal("recovery selected new work or reclassified its explicit observation")
	}
	var retired *jobqueue.Job
	for _, j := range out.History {
		if j.ID == pending.ID {
			copy := j
			retired = &copy
		}
	}
	if retired == nil || retired.Request != pending.Request || retired.Status != jobqueue.Failed ||
		!retired.Interrupted || retired.StartedAt != nil || retired.Activating {
		t.Fatal("orphan replayed rather than retired")
	}
	after := files(t, path)
	again := command(t, 0, path, "recover", "2026-12-15T12:03:00Z")
	if again.Selected.Current != out.Selected.Current || !reflect.DeepEqual(after, files(t, path)) {
		t.Fatal("repeat recovery changed already settled evidence")
	}
}

func TestDeploymentFixtureCLIRejectsUntrustedInput(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate-top":      strings.Replace(pausedJSON, `"rollout": "paused"`, `"rollout": "paused","rollout":"enabled"`, 1),
		"duplicate-window":   strings.Replace(rehearsalJSON, `"id": 2`, `"id":2,"id":99`, 1),
		"duplicate-step":     strings.Replace(pausedJSON, `"artifact": "alpha"`, `"artifact":"alpha","artifact":"beta"`, 1),
		"folded-key":         strings.Replace(pausedJSON, `"schema"`, `"Schema"`, 1),
		"unknown-path":       strings.Replace(pausedJSON, `"artifact": "alpha"`, `"artifact":"alpha","path":"/var/data"`, 1),
		"arbitrary-artifact": strings.Replace(pausedJSON, `"alpha"`, `"/var/data"`, 1),
		"bad-clock":          strings.Replace(pausedJSON, `00:00Z"`, `00:00"`, 1),
		"fraction-too-fine":  strings.Replace(pausedJSON, `00:00Z"`, `00:00.0000001Z"`, 1),
		"regressed-run":      strings.Replace(pausedJSON, `"run_at": "2026-12-15T12:00:00Z"`, `"run_at": "2026-12-15T11:00:00Z"`, 1),
		"missing-end":        strings.Replace(rehearsalJSON, `, "ends_at": "2026-12-15T12:05:00Z"`, "", 1),
		"null-windows":       strings.Replace(pausedJSON, `"windows": []`, `"windows": null`, 1),
		"trailing-object":    pausedJSON + "{}",
		"over-limit":         pausedJSON + strings.Repeat(" ", maxInput),
	} {
		t.Run(name, func(t *testing.T) {
			path := privatePath(t)
			command(t, 2, path, "run", raw)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid detached input created a root")
			}
		})
	}
}

func TestDeploymentFixtureCLIDoesNotAdoptRootsOrPeers(t *testing.T) {
	p := privatePath(t)
	must(t, os.Mkdir(p, 0700))
	must(t, os.WriteFile(filepath.Join(p, "unrelated"), []byte("unchanged"), 0600))
	before := files(t, p)
	command(t, 1, p, "run", pausedJSON)
	command(t, 1, p, "inspect", "2026-12-15T12:00:00Z")
	if !reflect.DeepEqual(before, files(t, p)) {
		t.Fatal("unrelated owned directory was touched")
	}

	path := privatePath(t)
	command(t, 0, path, "run", pausedJSON)
	live, err := holdRoot(path, false)
	must(t, err)
	command(t, 1, path, "inspect", "2026-12-15T12:00:00Z")
	live.Close()
	// Install a valid but separately initialized pair under the very same
	// paths. Its scope is not the original CLI root seal's lineage.
	base := filepath.Dir(path)
	must(t, os.Rename(filepath.Join(path, "ledger"), filepath.Join(base, "saved-ledger")))
	must(t, os.Rename(filepath.Join(path, "workspace"), filepath.Join(base, "saved-workspace")))
	unbound := staticjobs.Fixture{Ledger: filepath.Join(path, "ledger"),
		Workspace: release.PrivateWorkspace{Root: filepath.Join(path, "workspace")},
		Owner:     jobqueue.Owner{ProjectID: 1, EnvironmentID: 1}, Domain: domain}
	s, err := readScenario(strings.NewReader(pausedJSON))
	must(t, err)
	must(t, staticjobs.InitTimed(bg, unbound, s.policy, func() time.Time { return s.start }))
	before = files(t, path)
	command(t, 3, path, "inspect", "2026-12-15T12:00:00Z")
	command(t, 3, path, "recover", "2026-12-15T12:00:00Z")
	if !reflect.DeepEqual(before, files(t, path)) {
		t.Fatal("an unrelated but valid pair was modified by the adapter")
	}

	alias := filepath.Join(base, "noust-deploy-fixture-alias")
	must(t, os.Symlink(path, alias))
	command(t, 1, alias, "inspect", "2026-12-15T12:00:00Z")
}

func TestDeploymentFixtureCapturedParentAndSamplePins(t *testing.T) {
	path := privatePath(t)
	lab, err := holdRoot(path, true)
	must(t, err)
	defer lab.Close()
	f, err := lab.fixture()
	must(t, err)
	pin, err := protectedpath.CaptureParent(lab.dir)
	must(t, err)
	policy, err := readScenario(strings.NewReader(rehearsalJSON))
	must(t, err)
	clock := func() time.Time { return policy.start }
	base := filepath.Dir(path)
	must(t, os.Rename(path, filepath.Join(base, "old-root")))
	must(t, os.Mkdir(path, 0700))
	err = staticjobs.InitTimed(bg, f, policy.policy, clock)
	if !errors.Is(err, staticjobs.ErrFixture) {
		t.Fatal("a replaced parent admitted an initializer")
	}
	p := jobqueue.PairIdentity{Domain: domain, Generation: strings.Repeat("a", 64), Workspace: strings.Repeat("b", 64)}
	if q, err := jobqueue.InitTimedPairedPinned(bg, f.Ledger, f.Owner, p, policy.policy, clock, pin); q != nil || !errors.Is(err, jobqueue.ErrLab) {
		t.Fatal("lower ledger initializer ignored captured parent")
	}
	if _, err := f.Workspace.SeedTimedPairPinned(bg, release.Pair{Generation: p.Generation, Scope: p.Workspace}, pin); !errors.Is(err, release.ErrWorkspace) {
		t.Fatal("lower workspace initializer ignored captured parent")
	}
	for _, dir := range []string{path, filepath.Join(base, "old-root")} {
		names, err := os.ReadDir(dir)
		must(t, err)
		if len(names) != 0 {
			t.Fatal("rejected initialization touched either outer root")
		}
	}

	// A fixture-bound session must check artifact pins before publishing.
	good := privatePath(t)
	newLab, err := holdRoot(good, true)
	must(t, err)
	defer newLab.Close()
	must(t, newLab.createSources())
	f, err = newLab.fixture()
	must(t, err)
	must(t, staticjobs.InitTimed(bg, f, policy.policy, clock))
	must(t, newLab.publishMarker())
	session, err := staticjobs.OpenTimed(bg, f, clock)
	must(t, err)
	defer session.Close()
	alpha, err := newLab.source("alpha")
	must(t, err)
	if _, err := session.Stage(bg, alpha); !errors.Is(err, release.ErrPin) {
		t.Fatal("fixture-bound staging accepted an unpinned action")
	}
	beta := samples["beta"]
	if _, err := session.StagePinned(bg, alpha, beta.tree, beta.index); !errors.Is(err, release.ErrPin) {
		t.Fatal("fixture-bound staging accepted the wrong sample digests")
	}
	ls, err := os.ReadDir(filepath.Join(f.Workspace.Root, "releases"))
	must(t, err)
	if len(ls) != 0 {
		t.Fatal("wrong input was staged before comparing the sample pin")
	}
}
