// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	startupLimit = 12 * time.Second
	stopLimit    = 6 * time.Second // the held child's own drain is at most 5s
	reapLimit    = 2 * time.Second
)

var errStartup = errors.New("owned child did not prove readiness")

type childStatus struct {
	pid   int
	ready readiness
}

// Implemented by a real owned child. The interface also permits deterministic
// proof of supervisor ordering without substituting a production executable.
type worker interface {
	alive() bool
	wait(time.Duration) (clean, reaped bool)
	stop() (clean, reaped bool)
	status() childStatus
}

type ownedChild struct {
	process *os.Process
	pidfd   int
	done    chan struct{}
	// Wait result fields are written before done closes.
	exitErr                   error
	confirmedExit, failedExit bool
	ready                     readiness
}

func childArgs(a Approval) []string {
	return []string{"release", "serve-reload-local", "--root", a.Root, "--current", a.Current,
		"--sha256", a.Tree, "--index-sha256", a.Index, "--bind", "127.0.0.1:0", "--cap-fd", "3"}
}

// Once Cmd.Start succeeds, return its handle even on readiness failure.
// The supervisor owns stopping/reaping it before reporting any outcome.
// The caller pins its own spawning OS thread for the entire managed lifetime.
func launch(ctx context.Context, a Approval, indexBytes int64) (worker, error) {
	if ctx.Err() != nil {
		return nil, errStartup
	}
	capRead, capWrite, err := os.Pipe()
	if err != nil {
		return nil, errStartup
	}
	defer capRead.Close()
	defer capWrite.Close()
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		return nil, errStartup
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		return nil, errStartup
	}
	defer controlRead.Close()
	defer controlWrite.Close()

	// There is no caller-program search, shell, inherited user environment or
	// control forwarding. The owned child only receives the fixed private
	// output and capability pipes, plus an inert handoff input.
	cmd := exec.Command("/proc/self/exe", childArgs(a)...)
	cmd.Env = []string{"PATH=", "LANG=C", "LC_ALL=C", "TZ=UTC"}
	cmd.Dir = "/"
	cmd.Stdout = readyWrite
	cmd.ExtraFiles = []*os.File{capWrite, controlRead}
	pidfd := -1
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, PidFD: &pidfd}

	within, cancel := context.WithTimeout(ctx, startupLimit)
	defer cancel()
	if within.Err() != nil {
		return nil, errStartup
	}
	if err := cmd.Start(); err != nil {
		return nil, errStartup
	}
	child := &ownedChild{process: cmd.Process, pidfd: pidfd, done: make(chan struct{})}
	go func() {
		child.exitErr = cmd.Wait() // the only waiter for this child
		if state := cmd.ProcessState; state != nil {
			if result, ok := state.Sys().(syscall.WaitStatus); ok {
				child.confirmedExit = result.Exited() || result.Signaled()
				child.failedExit = result.Signaled() || result.Exited() && result.ExitStatus() > 0
			}
		}
		close(child.done)
	}()
	_ = capWrite.Close()
	_ = readyWrite.Close()
	_ = controlRead.Close()

	closeReads := context.AfterFunc(within, func() {
		_ = capRead.Close()
		_ = readyRead.Close()
	})
	defer closeReads()
	deadline, _ := within.Deadline()
	if pidfd < 0 || !consumeCapability(capRead, deadline) || readyRead.SetReadDeadline(deadline) != nil {
		return child, errStartup
	}
	r := bufio.NewReaderSize(readyRead, receiptSize)
	line, err := r.ReadSlice('\n')
	proof, valid := parseReady(line, a, indexBytes)
	if err != nil || !valid || r.Buffered() != 0 || within.Err() != nil || !child.alive() {
		return child, errStartup
	}
	child.ready = proof
	return child, nil
}

// The raw capability is never converted to text, retained by a child handle,
// forwarded to another process, logged, or used for a second network probe.
func consumeCapability(in *os.File, deadline time.Time) bool {
	var frame [66]byte
	defer clear(frame[:])
	if in.SetReadDeadline(deadline) != nil {
		return false
	}
	n, err := io.ReadFull(in, frame[:])
	if n != 65 || err != io.ErrUnexpectedEOF || frame[64] != '\n' {
		return false
	}
	for _, b := range frame[:64] {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func (p *ownedChild) exitDone() <-chan struct{} { return p.done }

func (p *ownedChild) waitedExit() (confirmed, failed bool) {
	select {
	case <-p.done:
		return p.confirmedExit, p.failedExit
	default:
		return false, false
	}
}

func (p *ownedChild) status() childStatus {
	return childStatus{pid: p.process.Pid, ready: p.ready}
}

type pollFD struct {
	fd              int32
	events, revents int16
}

func (p *ownedChild) alive() bool {
	select {
	case <-p.done:
		return false
	default:
	}
	if p.pidfd < 0 {
		return false
	}
	// The pidfd becomes readable on exit, even before Go finishes Wait.
	// Zero-time poll never reports a zombie as a running owned service.
	timeout := syscall.Timespec{}
	descriptor := pollFD{fd: int32(p.pidfd), events: 1} // POLLIN
	for range 3 {
		n, _, failure := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&descriptor)), 1,
			uintptr(unsafe.Pointer(&timeout)), 0, 0, 0)
		runtime.KeepAlive(p)
		if failure != syscall.EINTR {
			return failure == 0 && n == 0
		}
	}
	return false
}

func (p *ownedChild) wait(within time.Duration) (clean, reaped bool) {
	finished := func() (bool, bool) {
		if p.pidfd >= 0 {
			_ = syscall.Close(p.pidfd)
			p.pidfd = -1
		}
		return p.exitErr == nil, true
	}
	select {
	case <-p.done:
		return finished()
	default:
	}
	if within <= 0 {
		return false, false
	}
	t := time.NewTimer(within)
	defer t.Stop()
	select {
	case <-p.done:
		return finished()
	case <-t.C:
		return false, false
	}
}

func (p *ownedChild) stop() (clean, reaped bool) {
	if clean, done := p.wait(0); done {
		return clean, true
	}
	termErr := p.process.Signal(syscall.SIGTERM)
	if clean, done := p.wait(stopLimit); done {
		return clean && (termErr == nil || errors.Is(termErr, os.ErrProcessDone)), true
	}
	// No PID, process group, lookup, or fallback to killing something else.
	_ = p.process.Kill()
	_, done := p.wait(reapLimit)
	return false, done
}
