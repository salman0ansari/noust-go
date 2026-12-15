// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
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

type pairedDiskEntry struct {
	mode       os.FileMode
	dev, inode uint64
	bytes      string
}

// These are closed, owned test fixtures, not a live SQLite copy. Record
// exact bytes, symlink targets, modes, and inode identities without following links.
func pairedDisk(t *testing.T, fixtures ...Fixture) map[string]pairedDiskEntry {
	t.Helper()
	out := map[string]pairedDiskEntry{}
	for _, f := range fixtures {
		for _, root := range []string{f.Ledger, f.Workspace.Root} {
			must(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				i, err := d.Info()
				if err != nil {
					return err
				}
				st := i.Sys().(*syscall.Stat_t)
				e := pairedDiskEntry{mode: i.Mode(), dev: uint64(st.Dev), inode: st.Ino}
				switch {
				case i.Mode()&os.ModeSymlink != 0:
					e.bytes, err = os.Readlink(p)
				case i.Mode().IsRegular() && i.Size() <= 8<<20:
					var b []byte
					b, err = os.ReadFile(p)
					e.bytes = string(b)
				case i.IsDir():
				default:
					err = fmt.Errorf("unexpected fixture entry")
				}
				out[p] = e
				return err
			}))
		}
	}
	return out
}

const pairedRecoveryRoot = "NOUST_TEST_PAIRED_RECOVERY_ROOT"

func TestPairedStaticRecoveryTerminalChild(t *testing.T) {
	base := os.Getenv(pairedRecoveryRoot)
	if base == "" {
		return
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || filepath.Clean(base) != base ||
		!strings.HasPrefix(base, "/tmp/noust-paired-process-") {
		t.Fatal("invalid recovery process fixture")
	}
	s, err := openPaired(bg, pairedTestFixture(base, "one"), func(phase string) {
		if phase == "terminal" {
			fmt.Fprintln(os.Stdout, "phase:terminal")
			for {
				time.Sleep(time.Hour)
			}
		}
	})
	if s != nil {
		must(t, s.Close())
	}
	t.Fatalf("recovery returned before terminal checkpoint: %v", err)
}

func pairedKillRecovery(t *testing.T, base string, f Fixture, restored string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, 40*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPairedStaticRecoveryTerminalChild$", "-test.timeout=45s")
	cmd.Env = []string{"PATH=", "HOME=" + base, "LC_ALL=C", "TZ=UTC", pairedRecoveryRoot + "=" + base}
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
	line := make(chan string, 1)
	go func() { s := bufio.NewScanner(stdout); s.Scan(); line <- s.Text() }()
	select {
	case msg := <-line:
		if msg != "phase:terminal" {
			t.Fatalf("recovery did not pause at terminal: %q", msg)
		}
	case <-ctx.Done():
		t.Fatal("recovery child timed out")
	}
	pairedLink(t, f, restored)
	must(t, cmd.Process.Kill())
	err = cmd.Wait()
	waited = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("missing child signal exit: %v", err)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || stderr.Len() != 0 {
		t.Fatalf("bad recovery child exit %v: %s", status, stderr.String())
	}
}

func TestPairedFailedTerminalProcessReentry(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary Linux user")
	}
	for _, conflict := range []bool{false, true} {
		name := "clean"
		if conflict {
			name = "conflicting-current"
		}
		t.Run(name, func(t *testing.T) {
			base, err := os.MkdirTemp("/tmp", "noust-paired-process-")
			must(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			f := pairedTestFixture(base, "one")
			must(t, InitPaired(bg, f))
			p := pairedKill(t, base, "update", "switched", f)
			pairedKillRecovery(t, base, f, p.Before)
			q, err := jobqueue.OpenPaired(bg, f.Ledger, f.Owner, f.Domain)
			must(t, err)
			terminal, err := q.Get(bg, p.Approval.Request.ID)
			must(t, err)
			attempt, pending, err := q.Attempt(bg)
			must(t, err)
			must(t, q.Close())
			if !pending || attempt.Verdict != jobqueue.Failed || terminal.Status != jobqueue.Failed ||
				!terminal.Interrupted || terminal.FinishedAt == nil {
				t.Fatalf("missing durable Failed row before cleanup: %+v", terminal)
			}
			_, err = os.Lstat(filepath.Join(f.Workspace.Root, ".switch-journal"))
			must(t, err)
			change := func(id string) {
				tmp := filepath.Join(f.Workspace.Root, "test-replace")
				must(t, os.Symlink("releases/"+id, tmp))
				must(t, os.Rename(tmp, filepath.Join(f.Workspace.Root, "current")))
			}
			if conflict {
				change(p.Target) // modify only the owned disposable pointer
				before := pairedDisk(t, f)
				s, err := OpenPaired(bg, f)
				if s != nil {
					must(t, s.Close())
				}
				if !errors.Is(err, ErrReconcile) || !reflect.DeepEqual(pairedDisk(t, f), before) {
					t.Fatalf("Failed terminal conflict did not refuse without writes: %v", err)
				}
				pairedLink(t, f, p.Target)
				change(p.Before)
			}
			s, err := OpenPaired(bg, f)
			must(t, err)
			defer func() { must(t, s.Close()) }()
			got, err := s.Get(bg, terminal.ID)
			must(t, err)
			if !reflect.DeepEqual(got, terminal) {
				t.Fatal("durable Failed result or timestamp changed")
			}
			pairedRead(t, s, f, p.Before, pairedTestArtifacts(t)[p.BeforeLabel])
		})
	}
}

func TestPairedPendingFrameRefusesWrongPeerBeforeWrite(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary Linux user")
	}
	base, err := os.MkdirTemp("/tmp", "noust-paired-process-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	a, b := pairedTestFixture(base, "one"), pairedTestFixture(base, "two")
	must(t, InitPaired(bg, a))
	must(t, InitPaired(bg, b))
	p := pairedKill(t, base, "update", "switched", a)
	_, err = os.Lstat(filepath.Join(a.Workspace.Root, ".switch-journal"))
	must(t, err)
	before := pairedDisk(t, a, b)
	for _, mixed := range []Fixture{
		{Ledger: a.Ledger, Workspace: b.Workspace, Owner: a.Owner, Domain: a.Domain},
		{Ledger: b.Ledger, Workspace: a.Workspace, Owner: a.Owner, Domain: a.Domain},
	} {
		s, err := OpenPaired(bg, mixed)
		if s != nil {
			must(t, s.Close())
		}
		if !errors.Is(err, ErrReconcile) || !reflect.DeepEqual(pairedDisk(t, a, b), before) {
			t.Fatalf("wrong peer did not refuse before writes: %v", err)
		}
	}
	s, err := OpenPaired(bg, a)
	must(t, err)
	defer func() { must(t, s.Close()) }()
	job, err := s.Get(bg, p.Approval.Request.ID)
	must(t, err)
	if job.Status != jobqueue.Failed || !job.Interrupted {
		t.Fatalf("correct peer did not recover after refused opens: %+v", job)
	}
	pairedRead(t, s, a, p.Before, pairedTestArtifacts(t)[p.BeforeLabel])
}
