// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

const pairedTestChild = "NOUST_TEST_PAIRED_PROCESS_CHILD"

var pairedTestPhases = [...]string{"barrier", "prepared", "switched", "accepted", "receipted", "terminal", "acked"}

type pairedProbe struct {
	Phase       string
	Before      string
	Target      string
	BeforeLabel string
	TargetLabel string
	Approval    Approval
	Bootstrap   []jobqueue.Job
}

type pairedArtifact struct {
	Commit, Tree, Index string
	Files               map[string][]byte
}

func pairedDigest(body []byte) string {
	d := sha256.Sum256(body)
	return hex.EncodeToString(d[:])
}

func pairedTestArtifacts(t *testing.T) map[string]pairedArtifact {
	t.Helper()
	// The provenance fixture belongs to the previous static recovery lane.
	// Reuse its independent pins without importing Python or relying on the
	// product's hashing or reporting code for expected bytes.
	const golden = "19bca899bb768c2cfe15d4f1b3b306e0307096c0f9bcaf7f223467c9ef583608"
	b, err := os.ReadFile(filepath.Join("../../cmd/noust-go/testdata/static-runtime/fixture.json"))
	must(t, err)
	if pairedDigest(b) != golden {
		t.Fatal("pinned static fixture changed")
	}
	var doc struct {
		Versions map[string]struct {
			Commit string `json:"commit"`
			Tree   string `json:"tree_sha256"`
			Index  string `json:"index_sha256"`
			Files  []struct {
				Path string `json:"path"`
				Body []byte `json:"body_b64"`
				SHA  string `json:"sha256"`
			} `json:"files"`
		} `json:"versions"`
	}
	must(t, json.Unmarshal(b, &doc))
	out := make(map[string]pairedArtifact, len(doc.Versions))
	for label, v := range doc.Versions {
		files := make(map[string][]byte, len(v.Files))
		for _, f := range v.Files {
			if pairedDigest(f.Body) != f.SHA || files[f.Path] != nil {
				t.Fatal("invalid or duplicate fixture file")
			}
			files[f.Path] = f.Body
		}
		if len(files) != 3 || pairedDigest(files["index.html"]) != v.Index {
			t.Fatal("incorrect fixture")
		}
		out[label] = pairedArtifact{v.Commit, v.Tree, v.Index, files}
	}
	if len(out) != 2 || out["alpha"].Tree == "" || out["beta"].Tree == "" {
		t.Fatal("expected two fixture artifacts")
	}
	return out
}

func pairedTestFixture(base, name string) Fixture {
	return Fixture{
		Ledger:    filepath.Join(base, "queue-"+name),
		Workspace: release.PrivateWorkspace{Root: filepath.Join(base, "app-"+name)},
		Owner:     jobqueue.Owner{ProjectID: 4, EnvironmentID: 21}, Domain: "paired-static.example.test",
	}
}

func pairedTestStage(t *testing.T, s *Session, base, label string, artifact pairedArtifact) release.StageReceipt {
	t.Helper()
	src := release.Source{Dir: filepath.Join(base, "source-"+label), Commit: artifact.Commit}
	for name, payload := range artifact.Files {
		p := filepath.Join(src.Dir, filepath.FromSlash(name))
		must(t, os.MkdirAll(filepath.Dir(p), 0700))
		must(t, os.WriteFile(p, payload, 0600))
	}
	pin, err := s.Plan(bg, src)
	must(t, err)
	if pin.SHA256 != artifact.Tree || pin.IndexSHA256 != artifact.Index {
		t.Fatal("native review disagrees with fixture")
	}
	r, err := s.StageReviewed(bg, src, pin)
	must(t, err)
	if r.ID == "" || r.SHA256 != artifact.Tree || r.IndexSHA256 != artifact.Index {
		t.Fatal("staged bytes disagree with fixture")
	}
	return r
}

func pairedSubmit(t *testing.T, s *Session, f Fixture, id string, r release.StageReceipt) Approval {
	t.Helper()
	j, err := s.Submit(bg, id, r, Admission{Approved: true, Owner: f.Owner, Domain: f.Domain})
	must(t, err)
	kind := jobqueue.Deploy
	if r.ExpectedCurrent != "" {
		kind = jobqueue.Update
	}
	if j.ID != id || j.Type != kind || j.Owner != f.Owner || j.Domain != f.Domain ||
		j.ReleaseID != r.ID || j.Status != jobqueue.Pending {
		t.Fatal("incorrect actual pending row")
	}
	return Approval{
		Approved: true, Owner: f.Owner, Request: j.Request,
		ExpectedCurrent: r.ExpectedCurrent, SHA256: r.SHA256,
	}
}

func pairedRead(t *testing.T, s *Session, f Fixture, id string, artifact pairedArtifact) {
	t.Helper()
	proof, err := s.Inspect(bg)
	must(t, err)
	pairedLink(t, f, id)
	if id == "" {
		if proof != (release.Proof{}) {
			t.Fatalf("first interrupted deployment has a proof: %+v", proof)
		}
		return
	}
	if proof.Current != id || proof.SHA256 != artifact.Tree || proof.IndexSHA256 != artifact.Index {
		t.Fatalf("selected proof disagrees with fixture: %+v", proof)
	}
	body, live, err := s.VerifiedIndex(bg, id)
	must(t, err)
	if live.Current != id || live.SHA256 != artifact.Tree || live.IndexSHA256 != artifact.Index ||
		!bytes.Equal(body, artifact.Files["index.html"]) {
		t.Fatal("verified private index differs")
	}
	for name, data := range artifact.Files {
		raw, err := os.ReadFile(filepath.Join(f.Workspace.Root, "current", filepath.FromSlash(name)))
		must(t, err)
		if !bytes.Equal(raw, data) {
			t.Fatalf("selected artifact differs at %s", name)
		}
	}
}

func pairedLink(t *testing.T, f Fixture, expected string) {
	t.Helper()
	link, err := os.Readlink(filepath.Join(f.Workspace.Root, "current"))
	if expected == "" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected first selection %q: %v", link, err)
		}
		return
	}
	if err != nil || link != "releases/"+expected {
		t.Fatalf("expected relative releases/%s, observed %q, %v", expected, link, err)
	}
}

func pairedBeforeSwitch(phase string) bool {
	return phase == "barrier" || phase == "prepared"
}

func pairedAcceptedPhase(phase string) bool {
	return phase == "accepted" || phase == "receipted" || phase == "terminal" || phase == "acked"
}

// A new test-binary process runs the ordinary paired APIs using only the
// local fixture. The test-side hook emits a single phase line and parks until
// the caller SIGKILLs this process. No production failpoint, stdin command,
// environment selector or workflow is added to the runtime.
func TestPairedStaticProcessChild(t *testing.T) {
	if os.Getenv(pairedTestChild) != "yes" {
		return
	}
	base, profile, phase := os.Getenv("NOUST_TEST_PAIRED_ROOT"), os.Getenv("NOUST_TEST_PAIRED_PROFILE"), os.Getenv("NOUST_TEST_PAIRED_PHASE")
	known := false
	for _, p := range pairedTestPhases {
		known = known || p == phase
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || filepath.Clean(base) != base ||
		!strings.HasPrefix(base, "/tmp/noust-paired-process-") || !known ||
		(profile != "first" && profile != "update" && profile != "rollback") {
		t.Fatal("invalid disposable process fixture")
	}
	// The child inherits the Go package-test cwd to find the pinned
	// fixture; its writable release paths are all under the nominated root.
	artifacts := pairedTestArtifacts(t)
	f := pairedTestFixture(base, "one")
	p := pairedProbe{Phase: phase, TargetLabel: "alpha"}
	var armed atomic.Bool
	s, err := openPaired(bg, f, func(observed string) {
		if armed.Load() && phase == observed {
			must(t, json.NewEncoder(os.Stdout).Encode(p))
			for {
				time.Sleep(time.Hour)
			}
		}
	})
	must(t, err)
	defer s.Close()
	success := func(id, label string) string {
		t.Helper()
		r := pairedTestStage(t, s, base, label, artifacts[label])
		o, err := s.Run(bg, pairedSubmit(t, s, f, id, r))
		must(t, err)
		if o.Job.Status != jobqueue.Completed || o.Job.Interrupted || o.Proof.Current != r.ID {
			t.Fatal("failed bootstrap")
		}
		pairedRead(t, s, f, r.ID, artifacts[label])
		p.Bootstrap = append(p.Bootstrap, o.Job)
		return r.ID
	}

	switch profile {
	case "first":
		next := pairedTestStage(t, s, base, "alpha", artifacts["alpha"])
		p.Target = next.ID
		p.Approval = pairedSubmit(t, s, f, "00000003", next)
	case "update":
		p.Before, p.BeforeLabel, p.TargetLabel = success("00000001", "alpha"), "alpha", "beta"
		next := pairedTestStage(t, s, base, "beta", artifacts["beta"])
		p.Target = next.ID
		p.Approval = pairedSubmit(t, s, f, "00000003", next)
	case "rollback":
		p.Target = success("00000001", "alpha")
		p.Before, p.BeforeLabel = success("00000002", "beta"), "beta"
		j, err := s.SubmitRollback(bg, "00000003", p.Before, p.Target,
			Admission{Approved: true, Owner: f.Owner, Domain: f.Domain})
		must(t, err)
		if j.ID != "00000003" || j.Type != jobqueue.Rollback || j.Owner != f.Owner ||
			j.Domain != f.Domain || j.ReleaseID != p.Target || j.Status != jobqueue.Pending {
			t.Fatal("incorrect rollback admission")
		}
		p.Approval = Approval{
			Approved: true, Owner: f.Owner, Request: j.Request,
			ExpectedCurrent: p.Before, SHA256: artifacts["alpha"].Tree,
		}
	}

	if p.Before != p.Approval.ExpectedCurrent || p.Target == p.Before || p.Target == "" {
		t.Fatal("invalid before or target in subprocess setup")
	}
	// Arm the observer only after all known-good bootstrap operations.
	armed.Store(true)
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()
	_, err = s.Run(ctx, p.Approval)
	t.Fatalf("paired job returned without reaching %q: %v", phase, err)
}

func pairedKill(t *testing.T, base, profile, phase string, f Fixture) pairedProbe {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPairedStaticProcessChild$", "-test.timeout=45s")
	cmd.Env = []string{
		"PATH=", "HOME=" + base, "LC_ALL=C", "TZ=UTC",
		pairedTestChild + "=yes", "NOUST_TEST_PAIRED_ROOT=" + base,
		"NOUST_TEST_PAIRED_PROFILE=" + profile, "NOUST_TEST_PAIRED_PHASE=" + phase,
	}
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	must(t, cmd.Start())
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	line := make(chan []byte, 1)
	go func() {
		r := bufio.NewScanner(stdout)
		if r.Scan() {
			line <- append([]byte(nil), r.Bytes()...)
		} else {
			line <- nil
		}
	}()
	var got pairedProbe
	select {
	case b := <-line:
		if !json.Valid(b) {
			t.Fatalf("paired child did not reach %s; first line %q", phase, b)
		}
		must(t, json.Unmarshal(b, &got))
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s", phase)
	}
	if got.Phase != phase || got.Approval.Request.ID != "00000003" ||
		got.Approval.Request.ReleaseID != got.Target || got.Approval.Owner != f.Owner {
		t.Fatal("unexpected subprocess handshake")
	}
	expected := got.Target
	if pairedBeforeSwitch(phase) {
		expected = got.Before
	}
	pairedLink(t, f, expected)
	// The writer still holds its session lock at every checkpoint, even
	// after the journal is acknowledged. Concurrent open cannot recover it.
	limit, closeCheck := context.WithTimeout(ctx, 2*time.Second)
	other, err := OpenPaired(limit, f)
	closeCheck()
	if err == nil {
		must(t, other.Close())
		t.Fatal("a second paired session acquired the writer's fixture")
	}
	must(t, cmd.Process.Kill())
	err = cmd.Wait()
	waited = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("no process termination: %v; %s", err, stderr.String())
	}
	state, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !state.Signaled() || state.Signal() != syscall.SIGKILL || stderr.Len() != 0 {
		t.Fatalf("bad child exit %v; %s", state, stderr.String())
	}
	return got
}

func TestPairedStaticJobProcessRecovery(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("paired crash verification requires an ordinary Linux account")
	}
	artifacts := pairedTestArtifacts(t)
	for _, profile := range []string{"first", "update", "rollback"} {
		for _, phase := range pairedTestPhases {
			t.Run(profile+"/"+phase, func(t *testing.T) {
				base, err := os.MkdirTemp("/tmp", "noust-paired-process-")
				must(t, err)
				t.Cleanup(func() { _ = os.RemoveAll(base) })
				f := pairedTestFixture(base, "one")
				must(t, InitPaired(bg, f))
				p := pairedKill(t, base, profile, phase, f)
				id, label := p.Before, p.BeforeLabel
				interrupted := !pairedAcceptedPhase(phase)
				status := jobqueue.Failed
				if !interrupted {
					status, id, label = jobqueue.Completed, p.Target, p.TargetLabel
				}

				// Fresh opens have no approvals from the killed process
				// and never dispatch a job. Repeated opens must return
				// the exact terminal identity and timestamps, not re-age it.
				var prior jobqueue.Job
				for visit := 0; visit < 3; visit++ {
					s, err := OpenPaired(bg, f)
					must(t, err)
					func() {
						defer func() { must(t, s.Close()) }()
						got, err := s.Get(bg, p.Approval.Request.ID)
						must(t, err)
						if got.Request != p.Approval.Request || got.Owner != f.Owner ||
							got.Status != status || got.Interrupted != interrupted || got.Activating ||
							got.CancelRequested || got.CreatedAt.IsZero() || got.StartedAt == nil ||
							got.FinishedAt == nil || got.StartedAt.Before(got.CreatedAt) ||
							got.FinishedAt.Before(*got.StartedAt) {
							t.Fatalf("job recovery differs: %+v", got)
						}
						if visit != 0 && !reflect.DeepEqual(got, prior) {
							t.Fatal("the recovered terminal result changed across opens")
						}
						prior = got
						for _, previously := range p.Bootstrap {
							j, err := s.Get(bg, previously.ID)
							must(t, err)
							if !reflect.DeepEqual(j, previously) {
								t.Fatal("recovery changed an unrelated completed job")
							}
						}
						pairedRead(t, s, f, id, artifacts[label])
						if _, err := s.Run(bg, p.Approval); !errors.Is(err, jobqueue.ErrIdle) {
							t.Fatalf("recovered job was replayed or left runnable: %v", err)
						}
					}()
				}
			})
		}
	}
}

func TestPairedStaticRejectsCrossPairAndLegacyMixing(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("paired fixture requires an ordinary Linux account")
	}
	base, err := os.MkdirTemp("/tmp", "noust-paired-process-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	a, b, v1 := pairedTestFixture(base, "one"), pairedTestFixture(base, "two"), pairedTestFixture(base, "legacy")
	must(t, InitPaired(bg, a))
	must(t, InitPaired(bg, b))
	legacy, err := jobqueue.Init(bg, v1.Ledger, v1.Owner, jobqueue.Limits{})
	must(t, err)
	must(t, legacy.Close())
	must(t, v1.Workspace.Init(bg))

	mixed := a
	mixed.Ledger = b.Ledger
	foreign := a
	foreign.Domain = "other-synthetic.example.test"
	foreignOwner := a
	foreignOwner.Owner.ProjectID++
	queueV1 := a
	queueV1.Ledger = v1.Ledger
	rootV1 := a
	rootV1.Workspace = v1.Workspace
	for _, bad := range []Fixture{mixed, foreign, foreignOwner, v1, queueV1, rootV1} {
		if session, err := OpenPaired(bg, bad); err == nil {
			must(t, session.Close())
			t.Fatal("pair manager opened a differently bound fixture")
		}
	}

	if session, err := Open(bg, a); err == nil {
		must(t, session.Close())
		t.Fatal("legacy session acquired paired fixture")
	}
	v1Live, err := Open(bg, v1)
	must(t, err)
	must(t, v1Live.Close())
	for _, f := range []Fixture{a, b} {
		s, err := OpenPaired(bg, f)
		must(t, err)
		pairedRead(t, s, f, "", pairedArtifact{})
		must(t, s.Close())
	}
}
