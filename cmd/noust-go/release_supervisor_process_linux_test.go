// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type nativeSupervisorCommand struct {
	Seq uint64 `json:"seq"`
	Op  string `json:"op"`
}

type nativeSupervisorAck struct {
	Seq       uint64 `json:"seq"`
	Op        string `json:"op"`
	Result    string `json:"result"`
	State     string `json:"state"`
	LocalOnly bool   `json:"local_only"`
	Instance  uint64 `json:"instance"`
	Reason    string `json:"reason,omitempty"`

	PID        int    `json:"child_pid,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Current    string `json:"current,omitempty"`
	Tree       string `json:"sha256,omitempty"`
	Index      string `json:"index_sha256,omitempty"`
	IndexBytes int64  `json:"index_bytes,omitempty"`
}

type nativeSupervisorChild struct {
	ack       nativeSupervisorAck
	startTime uint64
}

type nativeSupervisorProcess struct {
	cmd    *exec.Cmd
	input  *os.File
	output *os.File
	read   *bufio.Reader
	stderr bytes.Buffer
	exe    os.FileInfo
	waited bool

	current string
	view    nativeHandoffView
}

func nativeSupervisorStart(t *testing.T, bin, home, root, current string, view nativeHandoffView) *nativeSupervisorProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	t.Cleanup(cancel)
	exe, err := os.Lstat(bin)
	nativeStaticMust(t, err)
	if !exe.Mode().IsRegular() {
		t.Fatal("test must execute the pinned installed payload, not a launcher script")
	}
	c := &nativeSupervisorProcess{exe: exe, current: current, view: view}
	c.cmd = exec.CommandContext(ctx, bin, "release", "supervise-local", "--root", root,
		"--current", current, "--sha256", view.tree, "--index-sha256", view.index)
	c.cmd.Dir = home
	c.cmd.Env = []string{"PATH=", "HOME=" + home, "TMPDIR=" + home, "LC_ALL=C", "TZ=UTC",
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(home, "data"), "NOUST_DATA_DIR=" + filepath.Join(home, "state")}
	c.cmd.Stderr = &c.stderr
	in, err := c.cmd.StdinPipe()
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = in.Close() })
	out, err := c.cmd.StdoutPipe()
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = out.Close() })
	// os/exec creates two distinct anonymous pipes; nothing is attached to
	// the supervisor's control or output except this test owner.
	c.input = in.(*os.File)
	c.output = out.(*os.File)
	c.read = bufio.NewReaderSize(out, 640)
	nativeStaticMust(t, c.cmd.Start())
	t.Cleanup(func() {
		if !c.waited {
			_ = c.input.Close()
			_ = c.cmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() { _ = c.cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = c.cmd.Process.Kill() // only the exact parent this test started
				<-done
			}
		}
	})
	return c
}

func nativeSupervisorProc(t *testing.T, pid, parent int, exe os.FileInfo) uint64 {
	t.Helper()
	if pid <= 1 || (parent != 0 && pid == parent) {
		t.Fatal("unexpected receipt PID")
	}
	// Never scan procfs or operate on an arbitrary process. The only numbers
	// inspected are our exec handle and children from its verified receipt.
	base := "/proc/" + strconv.Itoa(pid)
	stat, err := os.Open(filepath.Join(base, "stat"))
	nativeStaticMust(t, err)
	defer stat.Close()
	raw, err := io.ReadAll(io.LimitReader(stat, 4097))
	nativeStaticMust(t, err)
	s := string(raw)
	last := strings.LastIndexByte(s, ')')
	if len(raw) > 4096 || last < 0 || !strings.HasPrefix(s, strconv.Itoa(pid)+" (") {
		t.Fatal("unexpected owned process stat format")
	}
	fields := strings.Fields(s[last+1:])
	if len(fields) <= 19 || strings.ContainsAny(fields[0], "ZXTtx") {
		t.Fatal("owned process was not live")
	}
	ppid, err := strconv.Atoi(fields[1])
	nativeStaticMust(t, err)
	if parent != 0 && ppid != parent {
		t.Fatal("receipt did not identify a direct child of the test's supervisor")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	nativeStaticMust(t, err)
	if start == 0 {
		t.Fatal("missing owned process creation identity")
	}
	runningExe, err := os.Stat(filepath.Join(base, "exe"))
	nativeStaticMust(t, err)
	if !os.SameFile(exe, runningExe) {
		t.Fatal("owned parent or child did not execute the pinned installed binary")
	}
	return start
}

func (c *nativeSupervisorProcess) action(t *testing.T, seq uint64, op, result, state string, instance uint64, reason string) nativeSupervisorChild {
	t.Helper()
	cmd, err := json.Marshal(nativeSupervisorCommand{seq, op})
	nativeStaticMust(t, err)
	cmd = append(cmd, '\n')
	nativeStaticMust(t, c.input.SetWriteDeadline(time.Now().Add(time.Second)))
	n, err := c.input.Write(cmd)
	if err != nil || n != len(cmd) {
		t.Fatal("could not write complete owner-private supervisor frame")
	}
	nativeStaticMust(t, c.output.SetReadDeadline(time.Now().Add(18*time.Second)))
	line, err := c.read.ReadSlice('\n')
	if err != nil || len(line) > 512 {
		t.Fatal("no bounded supervisor acknowledgement")
	}
	var got nativeSupervisorAck
	nativeStaticMust(t, json.Unmarshal(line, &got))
	canonical, err := json.Marshal(got)
	nativeStaticMust(t, err)
	if !bytes.Equal(line, append(canonical, '\n')) {
		t.Fatal("supervisor returned extra or noncanonical acknowledgement fields")
	}
	if got.Seq != seq || got.Op != op || got.Result != result || got.State != state ||
		!got.LocalOnly || got.Instance != instance || got.Reason != reason {
		t.Fatalf("wrong supervisor disposition for %s sequence %d (expected %s/%s at instance %d)", op, seq, result, state, instance)
	}
	out := nativeSupervisorChild{ack: got}
	if state == "stopped" {
		if got.PID != 0 || got.Endpoint != "" || got.Current != "" || got.Tree != "" || got.Index != "" || got.IndexBytes != 0 {
			t.Fatal("stopped supervisor exposed stale child diagnostics")
		}
		return out
	}
	addr, err := netip.ParseAddrPort(got.Endpoint)
	if err != nil || addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() < 1024 || addr.String() != got.Endpoint {
		t.Fatal("running receipt lacked one private diagnostic endpoint")
	}
	if got.Current != c.current || got.Tree != c.view.tree || got.Index != c.view.index || got.IndexBytes != int64(len(c.view.body)) {
		t.Fatal("running receipt lacked independently pinned release readiness")
	}
	out.startTime = nativeSupervisorProc(t, got.PID, c.cmd.Process.Pid, c.exe)
	return out
}

func nativeSupervisorSame(t *testing.T, old, next nativeSupervisorChild) {
	t.Helper()
	if old.ack.PID <= 1 || old.ack.PID != next.ack.PID || old.startTime != next.startTime ||
		old.ack.Instance != next.ack.Instance || old.ack.Endpoint != next.ack.Endpoint ||
		old.ack.Current != next.ack.Current || old.ack.Tree != next.ack.Tree ||
		old.ack.Index != next.ack.Index || old.ack.IndexBytes != next.ack.IndexBytes {
		t.Fatal("status or refusal unexpectedly replaced the already ready child")
	}
}

func nativeSupervisorReaped(t *testing.T, old nativeSupervisorChild) {
	t.Helper()
	if old.ack.PID <= 1 || old.startTime == 0 {
		t.Fatal("test tried to inspect an unobserved child")
	}
	if _, err := os.Lstat("/proc/" + strconv.Itoa(old.ack.PID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("previous direct child had not been reaped")
	}
}

func (c *nativeSupervisorProcess) finish(t *testing.T, cause string) {
	t.Helper()
	nativeStaticMust(t, c.output.SetReadDeadline(time.Now().Add(12*time.Second)))
	switch cause {
	case "quit", "eof":
		nativeStaticMust(t, c.input.Close())
	case "term":
		nativeStaticMust(t, c.cmd.Process.Signal(syscall.SIGTERM))
	default:
		t.Fatal("unexpected test stop mode")
	}
	rest, err := io.ReadAll(io.LimitReader(c.read, 513))
	if err != nil || len(rest) != 0 {
		t.Fatalf("unexpected output or missing clean exit on %s", cause)
	}
	wait := c.cmd.Wait()
	c.waited = true
	if wait != nil || c.stderr.Len() != 0 {
		t.Fatalf("owned supervisor did not exit quietly and successfully on %s", cause)
	}
}

// This controller observes one installed ELF and its own direct held children.
// It never obtains the discarded bearer, dials a diagnostic endpoint, scans
// other processes, or sends signals to a receipt-listed PID.
func TestNativeStaticSupervisorProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("supply the SHA-256-pinned installed noust-go executable")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		t.Fatal("supervisor acceptance requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	outer, err := os.MkdirTemp("/tmp", "noust-supervisor-process-")
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(outer) })
	views, fixtures, paths := nativeHandoffMaterialize(t, outer)
	root := filepath.Join(outer, "workspace")
	run := func(t *testing.T, input []byte, op string, flags ...string) []byte {
		t.Helper()
		args := append([]string{op, "--root", root}, flags...)
		return nativeStaticRun(t, bin, outer, input, 0, args...)
	}
	publish := func(t *testing.T, i int, previous string) string {
		t.Helper()
		f := fixtures[i]
		flags := []string{"--source", paths[i], "--commit", f.Commit}
		raw := run(t, nil, "review-local", flags...)
		review := nativeStaticStatus(t, raw)
		if review.ExpectedCurrent != previous || review.SHA256 != f.Tree || review.IndexSHA256 != f.Index {
			t.Fatal("independent publish review did not match pinned fixture")
		}
		out := nativeStaticStatus(t, run(t, raw, "publish-local", append(flags, "--sha256", f.Tree, "--review", "-")...))
		if out.Current == "" || out.Current == previous || !strings.Contains(out.Current, "-"+f.Commit) {
			t.Fatal("separate writer did not create a distinct on-disk release")
		}
		nativeStaticCheckProof(t, out, out.Current, previous, f)
		nativeStaticReadback(t, root, out.Current, f)
		return out.Current
	}
	_ = run(t, nil, "init")
	a := publish(t, 0, "")
	start := func(t *testing.T) (*nativeSupervisorProcess, string, map[string]nativeHandoffDiskStamp) {
		t.Helper()
		home := filepath.Join(outer, "private-"+filepath.Base(t.Name()))
		nativeStaticMust(t, os.Mkdir(home, 0700))
		before := nativeHandoffSnapshot(t, home)
		p := nativeSupervisorStart(t, bin, home, root, a, views[0])
		return p, home, before
	}
	if !t.Run("restart-and-quit", func(t *testing.T) {
		diskA := nativeHandoffSnapshot(t, root)
		p, home, noHomeWrites := start(t)
		p.action(t, 1, "status", "status", "stopped", 0, "")
		parentBorn := nativeSupervisorProc(t, p.cmd.Process.Pid, 0, p.exe)
		first := p.action(t, 2, "start", "started", "running", 1, "")
		status := p.action(t, 3, "status", "status", "running", 1, "")
		nativeSupervisorSame(t, first, status)
		// Duplicate and a syntactically valid gap do not consume seq 4.
		nativeSupervisorSame(t, first, p.action(t, 3, "status", "refused", "running", 1, "sequence"))
		nativeSupervisorSame(t, first, p.action(t, 8, "status", "refused", "running", 1, "sequence"))
		nativeSupervisorSame(t, first, p.action(t, 4, "start", "refused", "running", 1, "already-running"))
		nativeSupervisorSame(t, first, p.action(t, 5, "status", "status", "running", 1, ""))
		nativeHandoffAssertSnapshot(t, root, diskA)

		// Only the separate authorized writer changes selected disk content.
		b := publish(t, 1, a)
		diskB := nativeHandoffSnapshot(t, root)
		nativeSupervisorSame(t, first, p.action(t, 6, "restart", "refused", "running", 1, "stale-pin"))
		nativeSupervisorSame(t, first, p.action(t, 7, "status", "status", "running", 1, ""))
		nativeHandoffAssertSnapshot(t, root, diskB)

		out := nativeStaticStatus(t, run(t, nil, "rollback-local", "--expect", b, "--id", a))
		nativeStaticCheckProof(t, out, a, b, fixtures[0])
		nativeStaticReadback(t, root, a, fixtures[0])
		diskRollback := nativeHandoffSnapshot(t, root)
		replacement := p.action(t, 8, "restart", "restarted", "running", 2, "")
		if first.ack.PID == replacement.ack.PID {
			t.Fatal("restart did not give a distinct ready child")
		}
		// Process-observable guarantee: the old PID is already gone, not
		// even a zombie, at the acknowledgement of a new ready child.
		nativeSupervisorReaped(t, first)
		nativeSupervisorSame(t, replacement, p.action(t, 9, "status", "status", "running", 2, ""))
		if nativeSupervisorProc(t, p.cmd.Process.Pid, 0, p.exe) != parentBorn {
			t.Fatal("restart replaced the supervisor instead of its child")
		}
		p.action(t, 10, "stop", "stopped", "stopped", 2, "")
		nativeSupervisorReaped(t, replacement)
		p.action(t, 11, "stop", "already-stopped", "stopped", 2, "")
		p.action(t, 12, "status", "status", "stopped", 2, "")
		last := p.action(t, 13, "restart", "started", "running", 3, "")
		p.action(t, 14, "quit", "quit", "stopped", 3, "")
		nativeSupervisorReaped(t, last)
		p.finish(t, "quit")
		nativeHandoffAssertSnapshot(t, root, diskRollback)
		nativeHandoffAssertSnapshot(t, home, noHomeWrites)
		t.Log("three verified ready instances; stale pin retained A; stopped children reaped")
	}) {
		return
	}
	// Prove both cancellation paths with a running genuine owned child.
	for _, mode := range []string{"eof", "term"} {
		t.Run("cleanup-"+mode, func(t *testing.T) {
			disk := nativeHandoffSnapshot(t, root)
			p, home, noHomeWrites := start(t)
			child := p.action(t, 1, "start", "started", "running", 1, "")
			nativeSupervisorSame(t, child, p.action(t, 2, "status", "status", "running", 1, ""))
			p.finish(t, mode)
			nativeSupervisorReaped(t, child)
			nativeHandoffAssertSnapshot(t, root, disk)
			nativeHandoffAssertSnapshot(t, home, noHomeWrites)
		})
	}
}
