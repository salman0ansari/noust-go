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
	"strings"
	"sync"
	"testing"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

const (
	firstDigest  = "30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18"
	secondDigest = "0070a7517901f6f1418b26aca976b2f811ee0cc029d017a9230a80d977d20225"
)

var bg = context.Background()

type lab struct {
	Fixture
	src     release.Source
	admit   Admission
	session *Session
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newLab(t *testing.T) *lab {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary user")
	}
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	f := Fixture{Ledger: filepath.Join(dir, "queue"), Workspace: release.PrivateWorkspace{Root: filepath.Join(dir, "app")},
		Owner: jobqueue.Owner{ProjectID: 4, EnvironmentID: 21}, Domain: "docs.example.test"}
	q, err := jobqueue.Init(bg, f.Ledger, f.Owner, jobqueue.Limits{})
	must(t, err)
	must(t, q.Close())
	must(t, f.Workspace.Init(bg))
	s, err := Open(bg, f)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	src := release.Source{Dir: filepath.Join(dir, "dist")}
	must(t, os.Mkdir(src.Dir, 0700))
	return &lab{f, src, Admission{Approved: true, Owner: f.Owner, Domain: f.Domain}, s}
}

func (l *lab) stage(t *testing.T, text string) release.StageReceipt {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(l.src.Dir, "index.html"), []byte(text), 0600))
	p, err := l.Workspace.Plan(bg, l.src)
	must(t, err)
	want := map[string]string{"first": firstDigest, "second": secondDigest}[text]
	if want == "" || p.SHA256 != want {
		t.Fatal("unexpected artifact")
	}
	r, err := l.Workspace.StageReviewed(bg, l.src, p)
	must(t, err)
	if r.ID == "" || r.SHA256 != want {
		t.Fatal("missing staged identity")
	}
	return r
}

func (l *lab) approve(t *testing.T, id string, r release.StageReceipt) Approval {
	t.Helper()
	j, err := l.session.Submit(bg, id, r, l.admit)
	must(t, err)
	kind := jobqueue.Deploy
	if r.ExpectedCurrent != "" {
		kind = jobqueue.Update
	}
	if j.Type != kind || j.Owner != l.Owner || j.Domain != l.Domain || j.ReleaseID != r.ID || j.Status != jobqueue.Pending {
		t.Fatal("incorrect admission")
	}
	return Approval{true, l.Owner, j.Request, r.ExpectedCurrent, r.SHA256}
}

func (l *lab) current(t *testing.T, id string) {
	t.Helper()
	p, err := l.Workspace.Inspect(bg)
	must(t, err)
	if p.Current != id {
		t.Fatalf("workspace current %q, want %q", p.Current, id)
	}
}

func (l *lab) require(t *testing.T, o Outcome, a Approval, want jobqueue.Status) {
	t.Helper()
	recorded, err := l.session.Get(bg, a.Request.ID)
	must(t, err)
	if !reflect.DeepEqual(o.Job, recorded) || recorded.Owner != l.Owner || recorded.Request != a.Request ||
		recorded.Status != want || recorded.Interrupted || recorded.StartedAt == nil || recorded.FinishedAt == nil ||
		recorded.Activating || recorded.CancelRequested {
		t.Fatalf("incorrect ledger outcome: %+v / %+v", o.Job, recorded)
	}
	if want == jobqueue.Completed {
		if !o.Proof.Changed || o.Proof.Current != recorded.ReleaseID || o.Proof.Previous != a.ExpectedCurrent || o.Proof.SHA256 != a.SHA256 {
			t.Fatalf("wrong outcome proof: %+v", o.Proof)
		}
		l.current(t, recorded.ReleaseID)
	} else if o.Proof != (release.Proof{}) {
		t.Fatal("unsuccessful operation returned an unexpected selection")
	}
}

func (l *lab) run(t *testing.T, a Approval) {
	t.Helper()
	o, err := l.session.Run(bg, a)
	must(t, err)
	l.require(t, o, a, jobqueue.Completed)
}

func TestReviewedJobHandoffAndRollback(t *testing.T) {
	l := newLab(t)
	s := l.session
	first := l.stage(t, "first")
	a := l.approve(t, "00000001", first)
	l.current(t, "")
	// The approved artifact is the pinned copy, not today's source.
	must(t, os.WriteFile(filepath.Join(l.src.Dir, "index.html"), []byte("new draft"), 0600))
	l.run(t, a)
	if _, err := s.Run(bg, a); err != jobqueue.ErrIdle {
		t.Fatal("second claim")
	}
	if _, err := s.Submit(bg, a.Request.ID, first, l.admit); err != jobqueue.ErrDuplicate {
		t.Fatal("duplicate ID")
	}
	second := l.stage(t, "second")
	next := l.approve(t, "00000002", second)
	l.run(t, next)
	revoked := l.admit
	revoked.Approved = false
	if _, err := s.SubmitRollback(bg, "00000003", second.ID, first.ID, revoked); err != ErrApproval {
		t.Fatal("rollback without admission")
	}
	for _, pair := range [][2]string{{"unknown", first.ID}, {second.ID, "unknown"}, {first.ID, second.ID}, {first.ID, first.ID}} {
		if _, err := s.SubmitRollback(bg, "00000003", pair[0], pair[1], l.admit); err != release.ErrSelection {
			t.Fatalf("invalid rollback accepted: %v", err)
		}
	}
	j, err := s.SubmitRollback(bg, "00000003", second.ID, first.ID, l.admit)
	must(t, err)
	if j.Type != jobqueue.Rollback || j.ReleaseID != first.ID {
		t.Fatal("wrong rollback identity")
	}
	back := Approval{true, l.Owner, j.Request, second.ID, firstDigest}
	wrong := back
	wrong.SHA256 = secondDigest
	if _, err := s.Run(bg, wrong); err != ErrApproval {
		t.Fatal("target digest mismatch accepted")
	}
	l.run(t, back)
	body, _, err := l.Workspace.VerifiedIndex(bg, first.ID)
	must(t, err)
	if string(body) != "first" {
		t.Fatal("rollback bytes")
	}
	must(t, s.Close())
	reopened, err := Open(bg, l.Fixture)
	must(t, err)
	defer reopened.Close()
	for _, approved := range []Approval{a, next, back} {
		row, err := reopened.Get(bg, approved.Request.ID)
		must(t, err)
		if row.Status != jobqueue.Completed || row.Interrupted {
			t.Fatal("lost completion")
		}
	}
	if _, err := reopened.SubmitRollback(bg, "00000004", second.ID, first.ID, l.admit); err != release.ErrSelection {
		t.Fatal("history substituted for a session-bound proof")
	}
	raw, err := os.ReadFile(filepath.Join(l.Ledger, "static-jobs.sqlite3"))
	must(t, err)
	for _, secret := range []string{first.Seal, second.Seal, firstDigest, secondDigest, l.Workspace.Root, l.src.Dir} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("private input leaked into the ledger")
		}
	}
}

func TestOperatorScopeAndIndependentDecisions(t *testing.T) {
	l := newLab(t)
	s := l.session
	r := l.stage(t, "first")
	for _, change := range []func(*Admission){
		func(a *Admission) { a.Approved = false },
		func(a *Admission) { a.Owner.EnvironmentID++ },
		func(a *Admission) { a.Owner.ProjectID++ },
		func(a *Admission) { a.Domain = "other.test" },
	} {
		admission := l.admit
		change(&admission)
		if _, err := s.Submit(bg, "00000001", r, admission); err != ErrApproval {
			t.Fatal("unauthorized admission")
		}
	}
	if _, err := s.Get(bg, "00000001"); err != jobqueue.ErrUnknown {
		t.Fatal("unauthorized record")
	}
	forged := r
	forged.Seal = strings.Repeat("0", 64)
	if _, err := s.Submit(bg, "00000001", forged, l.admit); err != release.ErrSelection {
		t.Fatal("forged receipt accepted")
	}
	if _, err := s.Submit(bg, "invalid", r, l.admit); err != jobqueue.ErrInvalid {
		t.Fatal("invalid ID accepted")
	}
	a := l.approve(t, "00000001", r)
	if _, err := s.Submit(bg, "00000002", r, l.admit); err != ErrPending {
		t.Fatal("more than one pending review")
	}
	for _, change := range []func(*Approval){
		func(a *Approval) { a.Approved = false },
		func(a *Approval) { a.Owner.ProjectID++ },
		func(a *Approval) { a.Owner.EnvironmentID++ },
		func(a *Approval) { a.Request.ID = "00000002" },
		func(a *Approval) { a.Request.ReleaseID = "20261213-000000-nogit" },
		func(a *Approval) { a.Request.Type = jobqueue.Update },
		func(a *Approval) { a.Request.Domain = "other.test" },
		func(a *Approval) { a.ExpectedCurrent = r.ID },
		func(a *Approval) { a.SHA256 = secondDigest },
	} {
		wrong := a
		change(&wrong)
		if _, err := s.Run(bg, wrong); err != ErrApproval {
			t.Fatal("mismatched or revoked decision accepted")
		}
	}
	row, err := s.Get(bg, a.Request.ID)
	must(t, err)
	if row.Status != jobqueue.Pending || row.StartedAt != nil {
		t.Fatal("refusal claimed a job")
	}
	l.current(t, "")
	l.run(t, a)
}

func TestPrivateFixtureRequired(t *testing.T) {
	l := newLab(t)
	must(t, l.session.Close())
	for _, change := range []func(*Fixture){
		func(f *Fixture) { f.Domain = "example.com" },
		func(f *Fixture) { f.Domain = "Upper.test" },
		func(f *Fixture) { f.Owner.EnvironmentID++ },
		func(f *Fixture) { f.Owner.ProjectID++ },
		func(f *Fixture) { f.Ledger = f.Workspace.Root },
		func(f *Fixture) { f.Workspace.Root = l.src.Dir },
		func(f *Fixture) { f.Workspace.Root = filepath.Dir(l.src.Dir) },
	} {
		broken := l.Fixture
		change(&broken)
		if s, err := Open(bg, broken); err == nil {
			s.Close()
			t.Fatal("wrong placement admitted")
		}
	}
}

func TestStageDriftFailsOnce(t *testing.T) {
	for _, mutation := range []string{"inventory", "bytes", "receipt", "root"} {
		t.Run(mutation, func(t *testing.T) {
			l := newLab(t)
			s := l.session
			r := l.stage(t, "first")
			a := l.approve(t, "00000001", r)
			switch mutation {
			case "inventory":
				l.stage(t, "second")
			case "bytes":
				must(t, os.WriteFile(filepath.Join(l.Workspace.Root, "releases", r.ID, "index.html"), []byte("other"), 0600))
			case "receipt":
				must(t, os.WriteFile(filepath.Join(l.Workspace.Root, "releases", r.ID, ".noust-checkpoint"), []byte("invalid"), 0600))
			case "root":
				must(t, os.Rename(l.Workspace.Root, l.Workspace.Root+"-orphan"))
				must(t, l.Workspace.Init(bg))
			}
			o, err := s.Run(bg, a)
			if err == nil {
				t.Fatal("stale receipt switched")
			}
			l.require(t, o, a, jobqueue.Failed)
			if _, err := s.Run(bg, a); err != jobqueue.ErrIdle {
				t.Fatal("failed attempt reclaimed")
			}
			if _, err := os.Lstat(filepath.Join(l.Workspace.Root, "current")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("stale work changed the selection")
			}
		})
	}
}

func TestConcurrentApprovalsConsumeOnce(t *testing.T) {
	l := newLab(t)
	a := l.approve(t, "00000001", l.stage(t, "first"))
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := l.session.Run(bg, a); results <- err }()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if err != jobqueue.ErrIdle {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("got %d successful runs", wins)
	}
	l.current(t, a.Request.ReleaseID)
}

func TestRollbackRechecksBothSelections(t *testing.T) {
	for _, mutation := range []string{"moved", "corrupt"} {
		t.Run(mutation, func(t *testing.T) {
			l := newLab(t)
			s := l.session
			first := l.stage(t, "first")
			l.run(t, l.approve(t, "00000001", first))
			second := l.stage(t, "second")
			l.run(t, l.approve(t, "00000002", second))
			rollback, err := s.SubmitRollback(bg, "00000003", second.ID, first.ID, l.admit)
			must(t, err)
			a := Approval{true, l.Owner, rollback.Request, second.ID, firstDigest}
			switch mutation {
			case "moved":
				// Model an independent, competing private-workspace operator.
				_, err = l.Workspace.Rollback(bg, second.ID, first.ID)
				must(t, err)
				o, err := s.Run(bg, a)
				if !errors.Is(err, release.ErrSelection) {
					t.Fatalf("stale base: %v", err)
				}
				l.require(t, o, a, jobqueue.Failed)
				l.current(t, first.ID)
			case "corrupt":
				p := filepath.Join(l.Workspace.Root, "releases", first.ID, "index.html")
				must(t, os.WriteFile(p, []byte("other"), 0600))
				o, err := s.Run(bg, a)
				if !errors.Is(err, ErrReconcile) || !errors.Is(err, release.ErrSwitch) {
					t.Fatalf("unverified rollback target: %v", err)
				}
				l.require(t, o, a, jobqueue.Failed)
				if _, err := s.SubmitRollback(bg, "00000004", second.ID, first.ID, l.admit); err != ErrReconcile {
					t.Fatal("continued after uncertain switch")
				}
				l.current(t, second.ID)
			}
		})
	}
}
