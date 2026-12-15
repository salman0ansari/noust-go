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

const timedCrashPhase = "NOUST_TEST_TIMED_CUT"
const timedCrashRoot = "NOUST_TEST_TIMED_FIXTURE"

type timedCrashReceipt struct {
	Phase  string
	Intent TimedIntent // inspection in the test parent, never imported for execution
}

func timedCrashChild(t *testing.T, phase string) {
	t.Helper()
	base := os.Getenv(timedCrashRoot)
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() ||
		filepath.Clean(base) != base || filepath.Dir(base) != "/tmp" ||
		!strings.HasPrefix(filepath.Base(base), "noust-protected-identity-") {
		t.Fatal("expected an isolated synthetic process fixture")
	}
	switch phase {
	case "claimed", "barrier", "switched", "accepted", "acked":
	default:
		t.Fatal("unknown cut")
	}
	f := protectedTestFixture(base, "cut")
	clock, set := timedTestClock()
	var a TimedApproval
	s, err := openTimed(bg, f, clock, func(step string) {
		if step != phase {
			return
		}
		set(timedStart) // a scheduled hold begins at this cut
		must(t, json.NewEncoder(os.Stdout).Encode(timedCrashReceipt{step, a.Intent}))
		var b [1]byte
		// The parent may close this pipe or kill this disposable process;
		// no input can cause it to continue switching once it is parked.
		_, _ = os.Stdin.Read(b[:])
		t.Fatal("parent disappeared before interruption")
	})
	must(t, err)
	defer s.Close()
	stage, _ := timedStageFor(t, s, f, "child-beta", pairedTestArtifacts(t)["beta"])
	_, a = timedAdmit(t, s, timedReviewFor(t, s, "da000002", stage, f))
	_, err = s.Run(bg, a)
	t.Fatalf("process did not reach %s: %v", phase, err)
}

func interruptTimedWorker(t *testing.T, f Fixture, phase string, first jobqueue.Job, art map[string]pairedArtifact) TimedIntent {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestTimedCrashReconciliation$", "-test.timeout=40s")
	base := filepath.Dir(f.Ledger)
	cmd.Env = []string{"PATH=", "HOME=" + base, "LC_ALL=C", timedCrashPhase + "=" + phase, timedCrashRoot + "=" + base}
	in, err := cmd.StdinPipe()
	must(t, err)
	defer in.Close()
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
	var got timedCrashReceipt
	if err := json.NewDecoder(io.LimitReader(stdout, 4096)).Decode(&got); err != nil {
		t.Fatalf("missing %s cut receipt: %v", phase, err)
	}
	i := got.Intent
	if got.Phase != phase || i.Owner != f.Owner || i.Request.ID != "da000002" ||
		i.Request.Type != jobqueue.Update || i.Request.Domain != f.Domain || i.Request.ReleaseID == first.ReleaseID ||
		i.Before != first.ReleaseID || i.BeforeTree != art["alpha"].Tree || i.BeforeIndex != art["alpha"].Index ||
		i.TargetTree != art["beta"].Tree || i.TargetIndex != art["beta"].Index {
		t.Fatal("child did not report the exact timed update")
	}
	selected := i.Request.ReleaseID
	if phase == "claimed" || phase == "barrier" {
		selected = first.ReleaseID
	}
	pairedLink(t, f, selected)
	clock, _ := timedTestClock()
	if s, err := OpenTimed(ctx, f, clock); s != nil || !errors.Is(err, jobqueue.ErrLocked) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("competing coordinator acquired a live ledger: %v", err)
	}
	must(t, ctx.Err())
	must(t, cmd.Process.Kill()) // only the disposable test child
	err = cmd.Wait()
	waited = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("unexpected test child termination: %v", err)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || stderr.Len() != 0 {
		t.Fatalf("unexpected test child status: %v %s", status, stderr.String())
	}
	pairedLink(t, f, selected)
	return i
}

// These are five actual test-process deaths on disposable local state,
// not host power failures or live deployments.
func TestTimedCrashReconciliation(t *testing.T) {
	if phase := os.Getenv(timedCrashPhase); phase != "" {
		timedCrashChild(t, phase)
		return
	}
	art := pairedTestArtifacts(t)
	for _, phase := range []string{"claimed", "barrier", "switched", "accepted", "acked"} {
		t.Run(phase, func(t *testing.T) {
			f := protectedTestFixture(protectedTestParent(t), "cut")
			clock, set := timedTestClock()
			must(t, InitTimed(bg, f, timedConfig(f, true), clock))
			start, err := OpenTimed(bg, f, clock)
			must(t, err)
			alpha, _ := timedStageFor(t, start, f, "alpha", art["alpha"])
			_, approval := timedAdmit(t, start, timedReviewFor(t, start, "da000001", alpha, f))
			first := timedRunOK(t, start, f, approval, art["alpha"])
			must(t, start.Close())

			intent := interruptTimedWorker(t, f, phase, first, art)
			set(timedStart)
			noClock := func() time.Time {
				t.Fatal("opening or reconciling an old attempt sampled the guard clock")
				return time.Time{}
			}
			before := pairedDisk(t, f)
			if s, err := OpenTimed(bg, f, noClock); s != nil || !errors.Is(err, ErrReconcile) {
				if s != nil {
					_ = s.Close()
				}
				t.Fatalf("clean open silently recovered timed work at %s: %v", phase, err)
			}
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("refused clean open changed a pending fixture")
			}

			status, selected, label := jobqueue.Failed, first.ReleaseID, "alpha"
			if phase == "accepted" || phase == "acked" {
				status, selected, label = jobqueue.Completed, intent.Request.ReleaseID, "beta"
			}
			var previous jobqueue.Job
			var finished map[string]pairedDiskEntry
			for visit := 0; visit < 2; visit++ {
				must(t, RecoverTimed(bg, f, noClock))
				s, err := OpenTimed(bg, f, noClock)
				must(t, err)
				j, err := s.Get(bg, intent.Request.ID)
				must(t, err)
				if j.Request != intent.Request || j.Owner != intent.Owner || j.Status != status ||
					j.Interrupted != (status == jobqueue.Failed) || j.CancelRequested || j.Activating ||
					j.StartedAt == nil || j.FinishedAt == nil || visit > 0 && !reflect.DeepEqual(j, previous) {
					t.Fatalf("unexpected or unstable settlement: %+v", j)
				}
				prior, err := s.Get(bg, first.ID)
				must(t, err)
				if !reflect.DeepEqual(prior, first) {
					t.Fatal("recovery changed prior successful history")
				}
				if _, err := s.Run(bg, TimedApproval{Approved: true, Intent: intent}); !errors.Is(err, jobqueue.ErrIdle) {
					t.Fatal("recovery revived an old timed approval")
				}
				timedRead(t, s, f, selected, art[label])
				must(t, s.Close())
				disk := pairedDisk(t, f)
				if visit == 1 && !reflect.DeepEqual(disk, finished) {
					t.Fatal("repeated reconciliation changed settled bytes")
				}
				finished, previous = disk, j
			}
			s, err := OpenTimed(bg, f, clock)
			must(t, err)
			defer s.Close()
			inert, _ := timedStageFor(t, s, f, "while-held", art["alpha"])
			if _, err := s.Review(bg, "da000003", inert); !errors.Is(err, jobqueue.ErrPolicyFrozen) {
				t.Fatal("recovery exempted a fresh request from the active window")
			}
		})
	}
}
