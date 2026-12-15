// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

type nativeRecoveryStatus struct {
	State string `json:"state"`
	Used  int    `json:"used"`
	Max   int    `json:"max"`
}

type nativeRecoveryAck struct {
	nativeSupervisorAck
	Recovery *nativeRecoveryStatus `json:"recovery,omitempty"`
}

type nativeRecoveryProcess struct {
	base        *nativeSupervisorProcess
	seq         uint64
	parentStart uint64
	opted       bool
}

func nativeRecoveryStart(t *testing.T, bin, home, root, current string, view nativeHandoffView, opted bool) *nativeRecoveryProcess {
	t.Helper()
	if !opted {
		return &nativeRecoveryProcess{base: nativeSupervisorStart(t, bin, home, root, current, view)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	t.Cleanup(cancel)
	exe, err := os.Lstat(bin)
	nativeStaticMust(t, err)
	if !exe.Mode().IsRegular() {
		t.Fatal("opt-in proof requires the canonical pinned executable")
	}
	p := &nativeSupervisorProcess{exe: exe, current: current, view: view}
	p.cmd = exec.CommandContext(ctx, bin, "release", "supervise-local", "--root", root,
		"--current", current, "--sha256", view.tree, "--index-sha256", view.index, "--recover-on-failure")
	p.cmd.Dir = home
	p.cmd.Env = []string{"PATH=", "HOME=" + home, "TMPDIR=" + home, "LC_ALL=C", "TZ=UTC",
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"NOUST_DATA_DIR=" + filepath.Join(home, "state")}
	p.cmd.Stderr = &p.stderr
	in, err := p.cmd.StdinPipe()
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = in.Close() })
	out, err := p.cmd.StdoutPipe()
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = out.Close() })
	p.input = in.(*os.File)
	p.output = out.(*os.File)
	p.read = bufio.NewReaderSize(out, 640)
	nativeStaticMust(t, p.cmd.Start())
	t.Cleanup(func() {
		if !p.waited {
			_ = p.input.Close()
			_ = p.cmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() { _ = p.cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = p.cmd.Process.Kill() // only this test's exec handle, never a reported PID
				<-done
			}
		}
	})
	return &nativeRecoveryProcess{base: p, opted: true}
}

func (p *nativeRecoveryProcess) command(t *testing.T, op string) (nativeRecoveryAck, nativeSupervisorChild) {
	t.Helper()
	if p.parentStart != 0 && nativeSupervisorProc(t, p.base.cmd.Process.Pid, 0, p.base.exe) != p.parentStart {
		t.Fatal("the test's supervisor identity changed")
	}
	if p.seq >= 2048 {
		t.Fatal("test exceeded its bounded supervisor frame count")
	}
	p.seq++
	request, err := json.Marshal(nativeSupervisorCommand{Seq: p.seq, Op: op})
	nativeStaticMust(t, err)
	request = append(request, '\n')
	nativeStaticMust(t, p.base.input.SetWriteDeadline(time.Now().Add(time.Second)))
	n, err := p.base.input.Write(request)
	if err != nil || n != len(request) {
		t.Fatal("could not write complete owner-private recovery frame")
	}
	nativeStaticMust(t, p.base.output.SetReadDeadline(time.Now().Add(18*time.Second)))
	line, err := p.base.read.ReadSlice('\n')
	if err != nil || len(line) > 512 {
		t.Fatal("missing bounded recovery acknowledgement")
	}
	var ack nativeRecoveryAck
	nativeStaticMust(t, json.Unmarshal(line, &ack))
	canonical, err := json.Marshal(ack)
	nativeStaticMust(t, err)
	if !bytes.Equal(line, append(canonical, '\n')) || ack.Seq != p.seq || ack.Op != op || !ack.LocalOnly {
		t.Fatal("extra, unsolicited, noncanonical, or incorrect recovery acknowledgement")
	}
	if p.opted != (ack.Recovery != nil) {
		t.Fatal("recovery fields appeared in the wrong protocol mode")
	}
	if r := ack.Recovery; r != nil {
		switch r.State {
		case "idle", "armed", "scheduled", "blocked", "failed", "exhausted":
		default:
			t.Fatal("unknown bounded recovery status")
		}
		if r.Max != 2 || r.Used < 0 || r.Used > r.Max {
			t.Fatal("reported attempts exceeded the fixed lifetime budget")
		}
	}
	child := nativeSupervisorChild{ack: ack.nativeSupervisorAck}
	switch ack.State {
	case "stopped":
		if ack.PID != 0 || ack.Endpoint != "" || ack.Current != "" || ack.Tree != "" || ack.Index != "" || ack.IndexBytes != 0 {
			t.Fatal("stopped recovery acknowledgement leaked child diagnostics")
		}
	case "running":
		addr, err := netip.ParseAddrPort(ack.Endpoint)
		v := p.base.view
		if err != nil || addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() < 1024 || addr.String() != ack.Endpoint ||
			ack.Current != p.base.current || ack.Tree != v.tree || ack.Index != v.index || ack.IndexBytes != int64(len(v.body)) {
			t.Fatal("recovery reported a child without exact pinned readiness")
		}
		child.startTime = nativeSupervisorProc(t, ack.PID, p.base.cmd.Process.Pid, p.base.exe)
	default:
		t.Fatal("unknown outer supervisor state")
	}
	return ack, child
}

func nativeRecoveryExpect(t *testing.T, a nativeRecoveryAck, result, state, phase string, instance uint64, used int) {
	t.Helper()
	if a.Result != result || a.State != state || a.Instance != instance || a.Reason != "" {
		t.Fatalf("unexpected %s disposition; expected %s/%s in instance %d", a.Op, result, state, instance)
	}
	if phase == "" {
		if a.Recovery != nil {
			t.Fatal("legacy receipt gained recovery state")
		}
	} else if a.Recovery == nil || a.Recovery.State != phase || a.Recovery.Used != used {
		t.Fatalf("unexpected %s policy state; expected %s with %d attempts", a.Op, phase, used)
	}
}

func nativeRecoveryPIDFDInfo(t *testing.T, fd, pid int) {
	t.Helper()
	f, err := os.Open("/proc/self/fdinfo/" + strconv.Itoa(fd))
	nativeStaticMust(t, err)
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, 4097))
	nativeStaticMust(t, err)
	if len(text) > 4096 {
		t.Fatal("owned pidfd identity exceeded its proof bound")
	}
	seen := false
	for _, line := range strings.Split(string(text), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok || name != "Pid" {
			continue
		}
		if seen || strings.TrimSpace(value) != strconv.Itoa(pid) {
			t.Fatal("pidfd no longer refers to the test-owned reported child")
		}
		seen = true
	}
	if !seen {
		t.Fatal("kernel did not attest the pidfd identity; refusing any signal")
	}
}

type nativeRecoveryPollFD struct {
	fd              int32
	events, revents int16
}

func nativeRecoveryFailOwnChild(t *testing.T, p *nativeRecoveryProcess, child nativeSupervisorChild) {
	t.Helper()
	// Linux uses these documented pidfd syscall numbers on amd64 and arm64.
	// There is intentionally no numeric-PID signal or fallback of any kind.
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Fatal("this opt-in proof requires Linux amd64/arm64 pidfd support")
	}
	const (
		pidfdOpen   uintptr = 434
		pidfdSignal uintptr = 424
		readable    int16   = 1
	)
	pid, ppid := child.ack.PID, p.base.cmd.Process.Pid
	if child.ack.State != "running" || child.startTime == 0 ||
		nativeSupervisorProc(t, pid, ppid, p.base.exe) != child.startTime {
		t.Fatal("failure target is not the same test-owned direct child")
	}
	fd, _, err := syscall.Syscall(pidfdOpen, uintptr(pid), 0, 0)
	if err != 0 || fd > 1<<30 {
		t.Fatal("stable pidfd unavailable; refusing any signal")
	}
	defer syscall.Close(int(fd))
	nativeRecoveryPIDFDInfo(t, int(fd), pid)
	if nativeSupervisorProc(t, pid, ppid, p.base.exe) != child.startTime {
		t.Fatal("child identity changed while opening its stable handle")
	}
	nativeRecoveryPIDFDInfo(t, int(fd), pid)
	if _, _, err := syscall.Syscall6(pidfdSignal, fd, uintptr(syscall.SIGKILL), 0, 0, 0, 0); err != 0 {
		t.Fatal("could not deliver the fault only through the verified owned handle")
	}
	// Start asking the controller for status only after this specific pidfd
	// observed exit; don't misread a pre-exit acknowledgement as a new child.
	deadline := time.Now().Add(4 * time.Second)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			t.Fatal("faulted child did not report exit on its owned pidfd")
		}
		d := nativeRecoveryPollFD{fd: int32(fd), events: readable}
		limit := syscall.NsecToTimespec(left.Nanoseconds())
		n, _, why := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&d)), 1,
			uintptr(unsafe.Pointer(&limit)), 0, 0, 0)
		runtime.KeepAlive(&d)
		runtime.KeepAlive(&limit)
		if why == syscall.EINTR {
			continue
		}
		if why != 0 || n != 1 || d.revents&readable == 0 {
			t.Fatal("faulted child did not report a bounded pidfd exit")
		}
		return
	}
}

func nativeRecoveryWait(t *testing.T, p *nativeRecoveryProcess, prior nativeSupervisorChild, running, phase string, instance uint64, used, pendingUsed int) nativeSupervisorChild {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for {
		a, next := p.command(t, "status")
		if a.Recovery != nil && a.Recovery.State == "scheduled" {
			if pendingUsed < 0 {
				t.Fatal("exhausted recovery unexpectedly scheduled another attempt")
			}
			nativeRecoveryExpect(t, a, "status", "stopped", "scheduled", prior.ack.Instance, pendingUsed)
			if time.Now().After(deadline) {
				t.Fatal("bounded recovery never reached the expected disposition")
			}
			time.Sleep(75 * time.Millisecond) // paced observations, not a retry request
			continue
		}
		nativeRecoveryExpect(t, a, "status", running, phase, instance, used)
		nativeSupervisorReaped(t, prior)
		if running == "running" && (next.ack.PID == prior.ack.PID || next.startTime == 0) {
			t.Fatal("automatic replacement was not a fresh verified direct child")
		}
		return next
	}
}

func nativeRecoveryHold(t *testing.T, p *nativeRecoveryProcess, phase string, instance uint64, used int) {
	t.Helper()
	// This is a lower bound on observed quiet time, not an assertion about
	// the exact backoff duration. It exceeds the longest supported delay.
	until := time.Now().Add(2500 * time.Millisecond)
	for {
		a, _ := p.command(t, "status")
		nativeRecoveryExpect(t, a, "status", "stopped", phase, instance, used)
		if !time.Now().Before(until) {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
}

func nativeRecoveryStarted(t *testing.T, p *nativeRecoveryProcess) nativeSupervisorChild {
	t.Helper()
	phase := ""
	if p.opted {
		phase = "armed"
	}
	a, child := p.command(t, "start")
	nativeRecoveryExpect(t, a, "started", "running", phase, 1, 0)
	return child
}

func nativeRecoveryQuit(t *testing.T, p *nativeRecoveryProcess, phase string, instance uint64, used int) {
	t.Helper()
	a, _ := p.command(t, "quit")
	nativeRecoveryExpect(t, a, "quit", "stopped", phase, instance, used)
	p.base.finish(t, "quit")
}

// Faults only owned synthetic children through verified pidfds. This test has
// no HTTP client, never retrieves a bearer, and does not listen on any port.
func TestNativeStaticRecoveryProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("supply the SHA-256-pinned installed noust-go executable")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		t.Fatal("private recovery proof requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	home, err := os.MkdirTemp("/tmp", "noust-static-recovery-process-")
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	views, fixtures, sources := nativeHandoffMaterialize(t, home)
	root := filepath.Join(home, "releases")
	run := func(t *testing.T, in []byte, op string, args ...string) []byte {
		t.Helper()
		return nativeStaticRun(t, bin, home, in, 0, append([]string{op, "--root", root}, args...)...)
	}
	publish := func(t *testing.T, i int, previous string) string {
		t.Helper()
		f := fixtures[i]
		args := []string{"--source", sources[i], "--commit", f.Commit}
		review := run(t, nil, "review-local", args...)
		approved := nativeStaticStatus(t, review)
		if approved.ExpectedCurrent != previous || approved.SHA256 != f.Tree || approved.IndexSHA256 != f.Index {
			t.Fatal("separate disk writer did not review the intended sealed bytes")
		}
		receipt := nativeStaticStatus(t, run(t, review, "publish-local", append(args, "--sha256", f.Tree, "--review", "-")...))
		if receipt.Current == "" || receipt.Current == previous || !strings.Contains(receipt.Current, "-"+f.Commit) {
			t.Fatal("expected a distinct fixture release")
		}
		nativeStaticCheckProof(t, receipt, receipt.Current, previous, f)
		nativeStaticReadback(t, root, receipt.Current, f)
		return receipt.Current
	}
	_ = run(t, nil, "init")
	aID := publish(t, 0, "")
	start := func(t *testing.T, opted bool) *nativeRecoveryProcess {
		t.Helper()
		childHome := filepath.Join(home, "controller-"+filepath.Base(t.Name()))
		nativeStaticMust(t, os.Mkdir(childHome, 0700))
		before := nativeHandoffSnapshot(t, childHome)
		t.Cleanup(func() { nativeHandoffAssertSnapshot(t, childHome, before) })
		p := nativeRecoveryStart(t, bin, childHome, root, aID, views[0], opted)
		a, _ := p.command(t, "status")
		phase := ""
		if opted {
			phase = "idle"
		}
		nativeRecoveryExpect(t, a, "status", "stopped", phase, 0, 0)
		p.parentStart = nativeSupervisorProc(t, p.base.cmd.Process.Pid, 0, p.base.exe)
		return p
	}
	t.Run("bounded-fresh-ready-instances", func(t *testing.T) {
		disk := nativeHandoffSnapshot(t, root)
		p := start(t, true)
		first := nativeRecoveryStarted(t, p)
		nativeRecoveryFailOwnChild(t, p, first)
		second := nativeRecoveryWait(t, p, first, "running", "armed", 2, 1, 0)
		nativeRecoveryFailOwnChild(t, p, second)
		third := nativeRecoveryWait(t, p, second, "running", "exhausted", 3, 2, 1)
		nativeRecoveryFailOwnChild(t, p, third)
		_ = nativeRecoveryWait(t, p, third, "stopped", "exhausted", 3, 2, -1)
		nativeRecoveryHold(t, p, "exhausted", 3, 2)
		nativeRecoveryQuit(t, p, "exhausted", 3, 2)
		nativeHandoffAssertSnapshot(t, root, disk)
		t.Log("one explicit start, exactly two fresh ready replacements, then lifetime exhaustion")
	})
	if !t.Run("drift-blocks-without-spending", func(t *testing.T) {
		p := start(t, true)
		first := nativeRecoveryStarted(t, p)
		bID := publish(t, 1, aID)
		out, still := p.command(t, "status")
		nativeRecoveryExpect(t, out, "status", "running", "armed", 1, 0)
		nativeSupervisorSame(t, first, still)
		diskB := nativeHandoffSnapshot(t, root)
		nativeRecoveryFailOwnChild(t, p, still)
		_ = nativeRecoveryWait(t, p, still, "stopped", "blocked", 1, 0, 0)
		nativeHandoffAssertSnapshot(t, root, diskB)
		rolled := nativeStaticStatus(t, run(t, nil, "rollback-local", "--expect", bID, "--id", aID))
		nativeStaticCheckProof(t, rolled, aID, bID, fixtures[0])
		nativeStaticReadback(t, root, aID, fixtures[0])
		diskA := nativeHandoffSnapshot(t, root)
		nativeRecoveryHold(t, p, "blocked", 1, 0)
		nativeRecoveryQuit(t, p, "blocked", 1, 0)
		nativeHandoffAssertSnapshot(t, root, diskA)
		t.Log("separate B selection blocked recovery at zero used; rollback did not rearm it")
	}) {
		return
	}
	t.Run("normal-stop", func(t *testing.T) {
		disk := nativeHandoffSnapshot(t, root)
		p := start(t, true)
		child := nativeRecoveryStarted(t, p)
		a, _ := p.command(t, "stop")
		nativeRecoveryExpect(t, a, "stopped", "stopped", "idle", 1, 0)
		nativeSupervisorReaped(t, child)
		nativeRecoveryHold(t, p, "idle", 1, 0)
		nativeRecoveryQuit(t, p, "idle", 1, 0)
		nativeHandoffAssertSnapshot(t, root, disk)
	})
	for _, mode := range []string{"eof", "term"} {
		t.Run("cleanup-"+mode, func(t *testing.T) {
			disk := nativeHandoffSnapshot(t, root)
			p := start(t, true)
			child := nativeRecoveryStarted(t, p)
			p.base.finish(t, mode)
			nativeSupervisorReaped(t, child)
			nativeHandoffAssertSnapshot(t, root, disk)
		})
	}
	t.Run("legacy-default-no-automatic-recovery", func(t *testing.T) {
		disk := nativeHandoffSnapshot(t, root)
		p := start(t, false)
		child := nativeRecoveryStarted(t, p)
		nativeRecoveryFailOwnChild(t, p, child)
		a, _ := p.command(t, "status")
		nativeRecoveryExpect(t, a, "status", "stopped", "", 1, 0)
		nativeSupervisorReaped(t, child)
		nativeRecoveryHold(t, p, "", 1, 0)
		nativeRecoveryQuit(t, p, "", 1, 0)
		nativeHandoffAssertSnapshot(t, root, disk)
	})
}
