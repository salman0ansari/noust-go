// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
)

const freezeCrashPhase = "NOUST_TEST_FREEZE_CRASH_PHASE"

type freezeCheckpoint struct {
	Phase  string
	Review Approval
}

// Only this test binary observes the checkpoint. The disposable child never
// performs recovery or receives a command telling it to resume.
func freezeCrashWriter(t *testing.T, phase string) {
	t.Helper()
	base := os.Getenv("NOUST_TEST_FREEZE_CRASH_ROOT")
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() ||
		filepath.Clean(base) != base || filepath.Dir(base) != "/tmp" ||
		!strings.HasPrefix(filepath.Base(base), "noust-protected-identity-") {
		t.Fatal("expected a private disposable fixture")
	}
	switch phase {
	case "claimed", "barrier", "switched", "accepted", "acked":
	default:
		t.Fatal("unexpected freeze checkpoint")
	}
	f := protectedTestFixture(base, "crash")
	var review Approval
	var s *FreezeSession
	var err error
	s, err = openFreeze(bg, f, func(step string) {
		if step != phase {
			return
		}
		// A hold wins before the slot is reserved. At every later cut the
		// slot must refuse it, even after journal acknowledgement.
		result, changeErr := s.ChangeFreeze(bg, freezeChange(1))
		if step == "claimed" {
			must(t, changeErr)
			if !result.Changed || !result.Frozen || result.Revision != 2 {
				t.Fatalf("hold did not commit: %+v", result)
			}
		} else if !errors.Is(changeErr, jobqueue.ErrPolicyBusy) || result != (jobqueue.PolicyResult{}) {
			t.Fatalf("hold crossed the reservation at %s: %+v %v", step, result, changeErr)
		}
		must(t, json.NewEncoder(os.Stdout).Encode(freezeCheckpoint{Phase: step, Review: review}))
		// The parent owns the only write end. If it exits early, do not
		// carry on with the release or leave a sleeping child behind.
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		t.Fatal("parent disappeared before interruption")
	})
	must(t, err)
	defer s.Close()
	old, err := s.Inspect(bg)
	must(t, err)
	if old.Current == "" {
		t.Fatal("expected an existing selection")
	}
	review = freezeEnqueue(t, s, f, "bb000002", old.Current, pairedTestArtifacts(t)["beta"])
	_, err = s.Run(bg, review)
	t.Fatalf("worker ended before its %s checkpoint: %v", phase, err)
}

func interruptFreezeWriter(t *testing.T, f Fixture, phase string, first jobqueue.Job, beta pairedArtifact) Approval {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestFreezeCrashProcessRecovery$", "-test.timeout=40s")
	base := filepath.Dir(f.Ledger)
	cmd.Env = []string{
		"PATH=", "HOME=" + base, "LC_ALL=C", "TZ=UTC",
		freezeCrashPhase + "=" + phase, "NOUST_TEST_FREEZE_CRASH_ROOT=" + base,
	}
	stdin, err := cmd.StdinPipe()
	must(t, err)
	defer stdin.Close()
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
	// CommandContext also bounds a child that never reaches the checkpoint.
	var report freezeCheckpoint
	if err := json.NewDecoder(io.LimitReader(stdout, 4096)).Decode(&report); err != nil {
		t.Fatalf("missing %s checkpoint: %v", phase, err)
	}
	review := report.Review
	if report.Phase != phase || !review.Approved || review.Owner != f.Owner ||
		review.Request.Domain != f.Domain || review.Request.Type != jobqueue.Update ||
		review.Request.ID != "bb000002" || review.ExpectedCurrent != first.ReleaseID ||
		review.Request.ReleaseID == "" || review.Request.ReleaseID == first.ReleaseID || review.SHA256 != beta.Tree {
		t.Fatal("checkpoint did not identify the exact update")
	}
	// A tentative switched pointer is not evidence of acceptance.
	want := review.Request.ReleaseID
	if phase == "claimed" || phase == "barrier" {
		want = first.ReleaseID
	}
	pairedLink(t, f, want)
	if other, err := OpenFreeze(ctx, f); other != nil || !errors.Is(err, jobqueue.ErrLocked) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("second writer did not see the live lease: %v", err)
	}
	must(t, ctx.Err())
	must(t, cmd.Process.Kill())
	err = cmd.Wait()
	waited = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("unexpected writer termination: %v; %s", err, stderr.String())
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || stderr.Len() != 0 {
		t.Fatalf("unexpected worker status: %v; %s", status, stderr.String())
	}
	pairedLink(t, f, want)
	return review
}

// These are real worker process deaths on local synthetic fixtures, not
// power-loss, host-crash, service restart or production deployment tests.
func TestFreezeCrashProcessRecovery(t *testing.T) {
	if phase := os.Getenv(freezeCrashPhase); phase != "" {
		freezeCrashWriter(t, phase)
		return
	}
	art := pairedTestArtifacts(t)
	for _, phase := range []string{"claimed", "barrier", "switched", "accepted", "acked"} {
		t.Run(phase, func(t *testing.T) {
			f := protectedTestFixture(protectedTestParent(t), "crash")
			must(t, InitFreeze(bg, f))
			start, err := OpenFreeze(bg, f)
			must(t, err)
			first := freezeCommit(t, start, f, freezeEnqueue(t, start, f, "aa000001", "", art["alpha"]), art["alpha"])
			must(t, start.Close())
			review := interruptFreezeWriter(t, f, phase, first, art["beta"])
			before := pairedDisk(t, f)
			if clean, err := OpenFreeze(bg, f); clean != nil || !errors.Is(err, ErrReconcile) {
				if clean != nil {
					_ = clean.Close()
				}
				t.Fatalf("clean open adopted unfinished work: %v", err)
			}
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("clean open modified interrupted state")
			}

			status, selected, label := jobqueue.Failed, first.ReleaseID, "alpha"
			revision := int64(1)
			if phase == "claimed" {
				status, revision = jobqueue.Cancelled, 2
			} else if phase == "accepted" || phase == "acked" {
				status, selected, label = jobqueue.Completed, review.Request.ReleaseID, "beta"
			}
			var prior jobqueue.Job
			for visit := 0; visit < 2; visit++ {
				must(t, RecoverFreeze(bg, f))
				s, err := OpenFreeze(bg, f)
				must(t, err)
				freezeCheckPolicy(t, s, revision)
				got, err := s.Get(bg, review.Request.ID)
				must(t, err)
				if got.Request != review.Request || got.Owner != f.Owner || got.Status != status ||
					got.Interrupted != (status == jobqueue.Failed) || got.CancelRequested || got.Activating ||
					got.StartedAt == nil || got.FinishedAt == nil || got.StartedAt.Before(got.CreatedAt) ||
					got.FinishedAt.Before(*got.StartedAt) || visit > 0 && !reflect.DeepEqual(got, prior) {
					t.Fatalf("wrong or unstable recovered job: %+v", got)
				}
				original, err := s.Get(bg, first.ID)
				must(t, err)
				if !reflect.DeepEqual(original, first) {
					t.Fatal("the previous completed job changed")
				}
				if _, err := s.Run(bg, review); !errors.Is(err, jobqueue.ErrIdle) {
					t.Fatalf("recovery revived an old approval: %v", err)
				}
				freezeRead(t, s, f, selected, art[label])
				must(t, s.Close())
				prior = got
			}
		})
	}
}
