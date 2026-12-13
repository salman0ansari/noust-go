// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo && (amd64 || arm64)

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/accessgo"
	"github.com/salman0ansari/noust-go/internal/accesssnapshot"
	"github.com/salman0ansari/noust-go/internal/backupgo"
	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/manifest"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

// This is conformance only. All authority is assigned by the test fixture,
// never by the archive, manifest, role names, queue, HTTP or a real account.
const recoveryDomain = "static.example.test"

func recoveryPolicyFixture(t *testing.T, base string) accesssnapshot.Request {
	t.Helper()
	root := filepath.Join(base, "policy")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, accesssnapshot.Filename)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_foreign_keys=on"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, file := range []string{"schema.sql", "seeds.sql", "profiles.sql"} {
		sqlText, err := os.ReadFile(filepath.Join("..", "..", "internal", "accesssnapshot", "testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(sqlText)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return accesssnapshot.Request{Root: root, SHA256: sha256.Sum256(content), Kind: accesssnapshot.Application,
		AccountID: 102, TeamID: 1, ProjectID: 11, EnvironmentID: 111, AppID: 1001, Domain: recoveryDomain}
}

// No user paths, tar bytes, database or credentials are accepted. Reopen
// the closed synthetic role fixture before every separate decision.
func recoveryAllowed(ctx context.Context, q accesssnapshot.Request) bool {
	s, err := accesssnapshot.Load(ctx, q)
	return err == nil && s.Can(q, accessgo.AppsDeploy) && s.Can(q, accessgo.BackupsRun)
}

func recoveryStage(t *testing.T, ctx context.Context, base string, w release.PrivateWorkspace, q accesssnapshot.Request, body, expected string) release.StageReceipt {
	t.Helper()
	if q.Domain != recoveryDomain || !recoveryAllowed(ctx, q) {
		t.Fatal("fixture precondition not met")
	}
	var treePin, stamp string
	switch body {
	case "first":
		treePin = "30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18"
		stamp = "040409"
	case "second":
		treePin = "0070a7517901f6f1418b26aca976b2f811ee0cc029d017a9230a80d977d20225"
		stamp = "040410"
	default:
		t.Fatal("not a synthetic fixture")
	}
	identity := backupgo.Identity{Domain: recoveryDomain, ID: "static-example-test_20261213_" + stamp, CreatedAt: "2026-12-13T04:04:09"}
	var buf bytes.Buffer
	artifact, err := backupgo.WriteStatic(ctx, &buf, identity, []backupgo.File{{Name: "index.html", Size: int64(len(body)), Contents: strings.NewReader(body)}})
	if err != nil {
		t.Fatal(err)
	}
	// Trusted test writer emits a fresh stream. Pin the compressed bytes
	// separately from the two fixed expected release tree digests above.
	pin := backupgo.Artifact{SizeBytes: int64(buf.Len()), Checksum: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))}
	if artifact != pin {
		t.Fatal("writer and independent digest disagree")
	}
	want := backupgo.Expectation{Domain: identity.Domain, ID: identity.ID, Artifact: pin, Target: backupgo.EmptyTarget}
	plan, err := backupgo.PreflightStatic(ctx, bytes.NewReader(buf.Bytes()), want)
	if err != nil || plan.Files != 1 || plan.Directories != 0 || plan.DataBytes != int64(len(body)) {
		t.Fatal("unexpected archive inventory")
	}
	dir, err := os.MkdirTemp(base, "noust-restore-")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "site")
	bad := want
	bad.Artifact.Checksum = strings.Repeat("0", 64)
	if _, err := backupgo.StageStatic(ctx, bytes.NewReader(buf.Bytes()), bad, dest); err == nil {
		t.Fatal("accepted wrong archive pin")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("bad pin left files")
	}
	stage, err := backupgo.StageStatic(ctx, bytes.NewReader(buf.Bytes()), want, dest)
	if err != nil {
		t.Fatal(err)
	}
	if stage.Plan != plan || stage.ReleaseSHA256 != treePin || stage.IndexBytes != int64(len(body)) {
		t.Fatal("wrong restored bytes")
	}
	if _, err := backupgo.StageStatic(ctx, bytes.NewReader(buf.Bytes()), want, dest); err == nil {
		t.Fatal("restore can overwrite an existing target")
	}
	src := release.Source{Dir: dest}
	review, err := w.Plan(ctx, src)
	if err != nil || review.ExpectedCurrent != expected || review.SHA256 != treePin || review.IndexSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) {
		t.Fatal("release review and independent tree pin disagree")
	}
	receipt, err := w.StageReviewed(ctx, src, review)
	if err != nil || receipt.ID == "" || receipt.ExpectedCurrent != expected || receipt.SHA256 != treePin || w.VerifyStage(ctx, receipt) != nil {
		t.Fatal("missing verified private stage")
	}
	if before, err := w.Inspect(ctx); err != nil || before.Current != expected {
		t.Fatal("staging selected a release")
	}
	return receipt
}

func TestStaticRecovery(t *testing.T) {
	if os.Getuid() == 0 || os.Getgid() == 0 {
		t.Skip("must run unprivileged")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := t.TempDir()
	if !strings.HasPrefix(base, "/tmp/") {
		t.Skip("run with TMPDIR=/tmp")
	}
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	doc, err := manifest.ParseJSON([]byte(`{"version":1,"applications":[{"domain":"static.example.test","type":"static","source":"https://example.test/static.git"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := doc.Preview(manifest.EmptyInventory())
	if err != nil || len(plan.Actions) != 1 || plan.Actions[0].Kind != "app.create" || plan.Actions[0].Target != recoveryDomain || len(plan.Warnings) != 0 {
		t.Fatal("fixture dry plan does not match the target")
	}
	operator := recoveryPolicyFixture(t, base)
	viewer := operator
	viewer.AccountID = 101
	disabled := operator
	disabled.AccountID = 103
	wrongScope := operator
	wrongScope.EnvironmentID = 112
	wrongPin := operator
	wrongPin.SHA256[0] ^= 0xff
	if !recoveryAllowed(ctx, operator) || recoveryAllowed(ctx, viewer) || recoveryAllowed(ctx, disabled) ||
		recoveryAllowed(ctx, wrongScope) || recoveryAllowed(ctx, wrongPin) {
		t.Fatal("fixture authorization mismatch")
	}
	owner := jobqueue.Owner{ProjectID: operator.ProjectID, EnvironmentID: operator.EnvironmentID}
	workspace := release.PrivateWorkspace{Root: filepath.Join(base, "app")}
	cfg := staticjobs.Fixture{Ledger: filepath.Join(base, "jobs"), Workspace: workspace, Owner: owner, Domain: recoveryDomain}
	if err := workspace.Init(ctx); err != nil {
		t.Fatal(err)
	}
	ledger, err := jobqueue.Init(ctx, cfg.Ledger, owner, jobqueue.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	session, err := staticjobs.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if session != nil {
			_ = session.Close()
		}
	}()
	admit := func(who accesssnapshot.Request) staticjobs.Admission {
		return staticjobs.Admission{Approved: recoveryAllowed(ctx, who), Owner: jobqueue.Owner{ProjectID: who.ProjectID, EnvironmentID: who.EnvironmentID}, Domain: who.Domain}
	}
	submit := func(id, body, current string) (jobqueue.Job, release.StageReceipt) {
		t.Helper()
		receipt := recoveryStage(t, ctx, base, workspace, operator, body, current)
		if _, err := session.Submit(ctx, id, receipt, admit(viewer)); err == nil {
			t.Fatal("viewer admitted")
		}
		if _, err := session.Get(ctx, id); err == nil {
			t.Fatal("unapproved job persisted")
		}
		j, err := session.Submit(ctx, id, receipt, admit(operator))
		if err != nil || j.ID != id || j.Domain != recoveryDomain || j.Owner != owner || j.ReleaseID != receipt.ID || j.Status != jobqueue.Pending {
			t.Fatalf("invalid admission: %v", err)
		}
		return j, receipt
	}
	run := func(j jobqueue.Job, before, body string, stage release.StageReceipt) release.Proof {
		t.Helper()
		expected := jobqueue.Request{ID: j.ID, Type: j.Type, Domain: recoveryDomain, ReleaseID: stage.ID}
		if j.Request != expected {
			t.Fatal("approved target differs from job")
		}
		// Admission and execution are distinct decisions. Disabled accounts
		// never become authority just because the stage and pins are correct.
		check := staticjobs.Approval{Approved: recoveryAllowed(ctx, disabled), Owner: owner, Request: expected,
			ExpectedCurrent: before, SHA256: stage.SHA256}
		if _, err := session.Run(ctx, check); err != staticjobs.ErrApproval {
			t.Fatal("denied activation reached a claim")
		}
		if pending, err := session.Get(ctx, j.ID); err != nil || pending.Status != jobqueue.Pending || pending.StartedAt != nil {
			t.Fatal("denied activation changed the ledger")
		}
		if verified, err := workspace.Inspect(ctx); err != nil || verified.Current != before {
			t.Fatal("denied activation changed the private selection")
		}
		check.Approved = recoveryAllowed(ctx, operator)
		out, err := session.Run(ctx, check)
		if err != nil || out.Job.Request != expected || out.Job.Status != jobqueue.Completed || out.Job.Owner != owner ||
			out.Job.FinishedAt == nil || !out.Proof.Changed || out.Proof.Current != stage.ID || out.Proof.Previous != before ||
			out.Proof.SHA256 != stage.SHA256 || out.Proof.IndexSHA256 != stage.IndexSHA256 {
			t.Fatalf("activation or ledger mismatch: %v", err)
		}
		checkFixtureGET(t, ctx, workspace, out.Proof, body)
		t.Logf("%s: receipt, durable completion and exact loopback bytes verified", j.Type)
		return out.Proof
	}
	j1, first := submit("11111111", "first", "")
	if j1.Type != jobqueue.Deploy {
		t.Fatal("not an initial deployment")
	}
	firstProof := run(j1, "", "first", first)
	j2, second := submit("22222222", "second", first.ID)
	if j2.Type != jobqueue.Update {
		t.Fatal("not an update")
	}
	run(j2, first.ID, "second", second)
	back, err := session.SubmitRollback(ctx, "33333333", second.ID, first.ID, admit(operator))
	if err != nil || back.Type != jobqueue.Rollback {
		t.Fatal("rollback not admitted")
	}
	run(back, second.ID, "first", first)
	cancelled, _ := submit("44444444", "second", first.ID)
	if job, err := session.Cancel(ctx, cancelled.ID); err != nil || job.Status != jobqueue.Cancelled {
		t.Fatal("queued cancellation failed")
	}
	orphan, _ := submit("55555555", "second", first.ID)
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	session = nil
	reopened, err := staticjobs.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for id, want := range map[string]jobqueue.Status{j1.ID: jobqueue.Completed, j2.ID: jobqueue.Completed, back.ID: jobqueue.Completed, cancelled.ID: jobqueue.Cancelled, orphan.ID: jobqueue.Failed} {
		j, err := reopened.Get(ctx, id)
		if err != nil || j.Status != want || j.Interrupted != (id == orphan.ID) || j.FinishedAt == nil {
			t.Fatal("restart replayed or lost an outcome")
		}
	}
	checkFixtureGET(t, ctx, release.PrivateWorkspace{Root: workspace.Root}, firstProof, "first")
	input, err := os.ReadFile(filepath.Join(operator.Root, accesssnapshot.Filename))
	if err != nil || sha256.Sum256(input) != operator.SHA256 {
		t.Fatal("changed role fixture")
	}
	t.Log("restart: three successes retained, one cancellation retained, interrupted pending job failed without replay")
}
