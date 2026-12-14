// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/salman0ansari/noust-go/internal/release"
)

const (
	checkLimit  = 4 * time.Second
	maxSequence = ^uint64(0)
)

// Run starts stopped after validating the initial private root. It holds no
// release lock across pipe I/O, process creation, signal, wait or receipt.
func Run(ctx context.Context, approved Approval, out io.Writer) error {
	return run(ctx, approved, out, false)
}

// RunWithFailureRecovery opts into a fixed lifetime retry budget.
func RunWithFailureRecovery(ctx context.Context, approved Approval, out io.Writer) error {
	return run(ctx, approved, out, true)
}

func run(ctx context.Context, approved Approval, out io.Writer, recoverFailures bool) (result error) {
	if ctx == nil || ctx.Err() != nil || os.Getuid() == 0 || os.Getuid() != os.Geteuid() ||
		os.Getgid() == 0 || os.Getgid() != os.Getegid() ||
		!release.ValidCheckPins(approved.Current, approved.Tree, approved.Index) {
		return ErrBoundary
	}
	in, reply, err := openPorts(out)
	if err != nil {
		return err
	}
	defer in.Close()
	defer reply.Close()
	resume := context.AfterFunc(ctx, func() { _ = in.Close() })
	defer resume()

	workspace := release.PrivateWorkspace{Root: approved.Root}
	var anchor release.IndexAnchor
	bind := func(ctx context.Context) (int64, error) {
		check, cancel := context.WithTimeout(ctx, checkLimit)
		defer cancel()
		var size int64
		err := workspace.WithHeldIndex(check, approved.Current, approved.Tree, approved.Index, anchor,
			func(held release.IndexAnchor, proof release.Proof, _ []byte) bool {
				anchor, size = held, proof.IndexBytes
				return true
			})
		return size, err
	}
	if _, err := bind(ctx); err != nil {
		return ErrBoundary
	}

	// Linux's parent-death signal follows the spawning thread, not just the
	// process. Keep exactly that thread alive until all owned work is reaped.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := actor{
		check: bind,
		start: func(ctx context.Context, bytes int64) (worker, error) {
			return launch(ctx, approved, bytes)
		},
	}
	defer func() {
		if !a.finish() && result == nil {
			result = ErrStop
		}
	}()
	if recoverFailures {
		a.recovery = newFailurePolicy(time.Now)
		return a.runRecovering(ctx, in, reply)
	}
	reader := bufio.NewReaderSize(in, commandSize)
	for {
		q, err := readCommand(reader, in)
		if ctx.Err() != nil || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return ErrProtocol
		}
		ack, quit, err := a.step(ctx, q)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		encoded, err := json.Marshal(ack)
		if err != nil || writeReceipt(ctx, reply, append(encoded, '\n')) != nil {
			if ctx.Err() != nil {
				return nil
			}
			return ErrProtocol
		}
		if quit {
			if ack.Result == "failed" {
				return ErrStop
			}
			return nil
		}
	}
}

type actor struct {
	check         func(context.Context) (int64, error)
	start         func(context.Context, int64) (worker, error)
	child         worker
	seq, instance uint64
	recovery      *failurePolicy

	// No replacement or acknowledgement may follow an unconfirmed reap.
	unconfirmed bool
}

func (a *actor) refresh() error {
	if a.child == nil || a.child.alive() {
		return nil
	}
	_, reaped := a.child.wait(reapLimit)
	if !reaped {
		return ErrStop
	}
	if a.recovery != nil {
		watched, ok := a.child.(exitWitness)
		if !ok {
			return ErrStop
		}
		confirmed, failed := watched.waitedExit()
		if !confirmed {
			return ErrStop
		}
		a.recovery.observeExit(failed)
	}
	a.child = nil
	return nil
}

func (a *actor) closeWorker() (bool, error) {
	if a.child == nil {
		return true, nil
	}
	if a.recovery != nil {
		a.recovery.cancelPending()
	}
	clean, reaped := a.child.stop()
	if reaped && a.recovery != nil {
		watched, ok := a.child.(exitWitness)
		if ok {
			reaped, _ = watched.waitedExit()
		} else {
			reaped = false
		}
	}
	if !reaped {
		a.unconfirmed = true
		return false, ErrStop
	}
	a.child = nil
	return clean, nil
}

func (a *actor) finish() bool {
	if a.unconfirmed {
		// Already sent the bounded forced fallback. Never signal a second
		// process or report success while kernel reap is still uncertain.
		_, _ = a.child.wait(0)
		return false
	}
	clean, err := a.closeWorker()
	return err == nil && clean
}

func (a *actor) receipt(q command, result, reason string) receipt {
	out := receipt{
		Seq: q.Seq, Op: q.Op, LocalOnly: true, Result: result, Reason: reason,
		State: "stopped", Instance: a.instance,
	}
	if a.child != nil {
		held := a.child.status()
		out.State, out.ChildPID = "running", held.pid
		out.Endpoint, out.Current, out.Tree = held.ready.Endpoint, held.ready.Current, held.ready.Tree
		out.Index, out.IndexBytes = held.ready.Index, held.ready.IndexBytes
	}
	return out
}

func (a *actor) step(ctx context.Context, q command) (receipt, bool, error) {
	if a.unconfirmed {
		return receipt{}, false, ErrStop
	}
	expected := a.seq != maxSequence && q.Seq == a.seq+1
	if expected && a.recovery != nil && (q.Op == "stop" || q.Op == "quit") {
		// An in-order operator stop wins over a concurrently observed exit.
		a.recovery.cancelPending()
	}
	if err := a.refresh(); err != nil {
		return receipt{}, false, err
	}
	if !expected {
		return a.receipt(q, "refused", "sequence"), false, nil
	}
	// Once a recognised command has the expected sequence its disposition
	// is final, including semantic refusals and failures.
	a.seq = q.Seq
	if a.recovery != nil && a.recovery.phase == recoveryScheduled && (q.Op == "start" || q.Op == "restart") {
		a.recovery.cancelPending()
	}
	result, reason := "", ""
	quit := false
	switch q.Op {
	case "status":
		result = "status"
	case "stop", "quit":
		quit = q.Op == "quit"
		result = "already-stopped"
		if a.child != nil {
			clean, err := a.closeWorker()
			if err != nil {
				return receipt{}, false, err
			}
			if !clean {
				return a.receipt(q, "failed", "stop"), quit, nil
			}
			result = "stopped"
		}
		if quit {
			result = "quit"
		}
	case "start", "restart":
		var err error
		result, reason, err = a.transition(ctx, q.Op)
		if err != nil {
			return receipt{}, false, err
		}
	default:
		return receipt{}, false, ErrProtocol
	}
	if err := a.refresh(); err != nil {
		return receipt{}, false, err
	}
	if a.child == nil && (result == "started" || result == "restarted") {
		result, reason = "failed", "startup"
	}
	return a.receipt(q, result, reason), quit, nil
}

func (a *actor) transition(ctx context.Context, op string) (string, string, error) {
	running := a.child != nil
	if running && op == "start" {
		return "refused", "already-running", nil
	}
	if a.instance == maxSequence {
		return "refused", "instance-limit", nil
	}
	// Essential ordering: stale selection or a different root cannot
	// disrupt the currently held service. This check releases its lease
	// before interacting with the child.
	expected, err := a.check(ctx)
	if err != nil || expected < 1 {
		return "refused", "stale-pin", nil
	}
	if running {
		clean, err := a.closeWorker()
		if err != nil {
			return "", "", err
		}
		if !clean {
			return "failed", "stop", nil
		}
		// The path may have changed while the old child drained. Do not
		// spawn on an unanchored or stale selection to recover from that.
		current, err := a.check(ctx)
		if err != nil || current != expected {
			return "failed", "stale-pin", nil
		}
	}
	if ready, reason, err := a.startVerified(ctx, expected, nil); err != nil {
		return "", "", err
	} else if !ready {
		return "failed", reason, nil
	}
	if running {
		return "restarted", "", nil
	}
	return "started", "", nil
}

func (a *actor) startVerified(ctx context.Context, expected int64, beforeLaunch func() bool) (bool, string, error) {
	if ctx.Err() != nil || (beforeLaunch != nil && !beforeLaunch()) {
		return false, "startup", nil
	}
	provisional, err := a.start(ctx, expected)
	a.child = provisional
	reason := "startup"
	if err == nil && a.child != nil && a.child.alive() {
		// Neither the child READY bytes nor its endpoint bear independent
		// authority to switch roots. Reverify the exact boot anchor after
		// READY, then confirm again that the same child is not exiting.
		current, verifyErr := a.check(ctx)
		switch {
		case verifyErr != nil || current != expected:
			reason = "stale-pin"
		case ctx.Err() == nil && a.child.alive():
			a.instance++
			return true, "", nil
		}
	}
	if _, err := a.closeWorker(); err != nil {
		return false, "", err
	}
	return false, reason, nil
}
