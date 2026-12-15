// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64) && cgo

package deliveryworker

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

const requestLimit = 3 * time.Second
const runLimit = 30 * time.Second
const joinLimit = 8 * time.Second

// Only the trusted paired adapter and private in-package test doubles implement
// this interface. Run holds its session mutex; Get and Cancel do not.
type actorSession interface {
	Submit(context.Context, string, release.StageReceipt, staticjobs.Admission) (jobqueue.Job, error)
	Get(context.Context, string) (jobqueue.Job, error)
	Cancel(context.Context, string) (jobqueue.Job, error)
	Run(context.Context, staticjobs.Approval) (staticjobs.Outcome, error)
}

type engine struct {
	session actorSession
	owner   jobqueue.Owner
	domain  string
	stage   release.StageReceipt
	phase   string
	job     jobqueue.Job
}

type action struct {
	reply  receipt
	launch *staticjobs.Approval
	quit   bool
	fatal  error
}
type completion struct {
	actual staticjobs.Outcome
	err    error
}

func checkedJob(e *engine, j jobqueue.Job, id string) bool {
	return j.ID == id && j.Owner == e.owner && j.Domain == e.domain && (j.Type == jobqueue.Deploy || j.Type == jobqueue.Update) &&
		release.ValidCheckPins(j.ReleaseID, zeroTree, zeroTree) && j.Status.State() != ""
}

const zeroTree = "0000000000000000000000000000000000000000000000000000000000000000"

func jobReply(r receipt, j jobqueue.Job) receipt {
	r.Job, r.Kind, r.State, r.ReleaseID = j.ID, string(j.Type), string(j.Status), j.ReleaseID
	r.Interrupted, r.CancelRequested, r.Activating = &j.Interrupted, &j.CancelRequested, &j.Activating
	return r
}

func (e *engine) act(ctx context.Context, q command) action {
	r := receipt{Seq: q.Seq, Op: q.Op, Result: "ok", LocalOnly: true}
	refuse := func(reason string) action {
		r.Result, r.Reason = "refused", reason
		return action{reply: r}
	}
	uncertain := func() action {
		a := refuse("recovery_required")
		a.fatal = errUncertain
		return a
	}
	switch q.Op {
	case "status":
		r.State = e.phase
		return action{reply: r}
	case "quit":
		return action{reply: r, quit: true}
	case "get":
		j, err := e.session.Get(ctx, q.Job)
		if errors.Is(err, jobqueue.ErrUnknown) {
			return refuse("not_found")
		}
		if err != nil || !checkedJob(e, j, q.Job) {
			return refuse("unavailable")
		}
		return action{reply: jobReply(r, j)}
	}
	if e.phase == "readonly" {
		return refuse("readonly")
	}
	switch q.Op {
	case "submit":
		if e.phase != "ready" {
			return refuse("invalid_phase")
		}
		kind := jobqueue.Deploy
		if e.stage.ExpectedCurrent != "" {
			kind = jobqueue.Update
		}
		j, err := e.session.Submit(ctx, q.Job, e.stage, staticjobs.Admission{Approved: true, Owner: e.owner, Domain: e.domain})
		switch {
		case errors.Is(err, jobqueue.ErrDuplicate):
			return refuse("duplicate")
		case errors.Is(err, release.ErrSelection), errors.Is(err, release.ErrPin), errors.Is(err, staticjobs.ErrPending), errors.Is(err, jobqueue.ErrFull):
			return refuse("unavailable")
		case err != nil:
			return uncertain()
		}
		if !checkedJob(e, j, q.Job) || j.Type != kind || j.ReleaseID != e.stage.ID || j.Status != jobqueue.Pending || j.Activating || j.CancelRequested {
			return uncertain()
		}
		e.job, e.phase = j, "queued"
		r.Result = "queued"
		return action{reply: jobReply(r, j)}
	case "approve":
		if e.phase != "queued" {
			return refuse("invalid_phase")
		}
		if q.Job != e.job.ID || q.Stage != e.stage.ID || q.Expect == nil || *q.Expect != e.stage.ExpectedCurrent ||
			q.Tree != e.stage.SHA256 || q.Index != e.stage.IndexSHA256 {
			return refuse("pin_mismatch")
		}
		j, err := e.session.Get(ctx, q.Job)
		if err != nil || !checkedJob(e, j, q.Job) || j.Request != e.job.Request || j.Status != jobqueue.Pending || j.Activating || j.CancelRequested {
			return refuse("not_pending")
		}
		r.Result = "approved"
		return action{reply: jobReply(r, j), launch: &staticjobs.Approval{Approved: true, Owner: e.owner, Request: e.job.Request,
			ExpectedCurrent: e.stage.ExpectedCurrent, SHA256: e.stage.SHA256}}
	case "cancel":
		if (e.phase != "queued" && e.phase != "running") || q.Job != e.job.ID {
			return refuse("not_cancellable")
		}
		j, err := e.session.Cancel(ctx, q.Job)
		if errors.Is(err, jobqueue.ErrTransition) || errors.Is(err, jobqueue.ErrUnknown) {
			return refuse("not_cancellable")
		}
		if err != nil || !checkedJob(e, j, q.Job) || j.Request != e.job.Request {
			return uncertain()
		}
		switch j.Status {
		case jobqueue.Cancelled:
			if e.phase == "queued" {
				e.phase = "retired"
			}
		case jobqueue.Running:
			if !j.CancelRequested || j.Activating {
				return uncertain()
			}
		default:
			return uncertain()
		}
		return action{reply: jobReply(r, j)}
	default:
		return refuse("invalid_operation")
	}
}

func (e *engine) complete(ctx context.Context, c completion, closing bool) error {
	e.phase = "retired"
	if errors.Is(c.err, staticjobs.ErrReconcile) {
		return errUncertain
	}
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestLimit)
	defer cancel()
	j, err := e.session.Get(check, e.job.ID)
	if err != nil || !checkedJob(e, j, e.job.ID) || j.Request != e.job.Request || j.Activating {
		return errUncertain
	}
	switch j.Status {
	case jobqueue.Completed:
		p := c.actual.Proof
		if c.err != nil || c.actual.Job.Status != jobqueue.Completed || c.actual.Job.Request != j.Request ||
			!p.Changed || p.Current != e.stage.ID || p.Previous != e.stage.ExpectedCurrent ||
			p.SHA256 != e.stage.SHA256 || p.IndexSHA256 != e.stage.IndexSHA256 {
			return errUncertain
		}
		return nil
	case jobqueue.Cancelled, jobqueue.Failed:
		// This is a durable terminal fact, not a claim that any switch
		// succeeded. The client can fetch it by exact job ID.
		return nil
	case jobqueue.Pending:
		// EOF/TERM can win before Run claims. Leave the original queued
		// row untouched for explicit recovery, not a guessed terminal state.
		if closing && (errors.Is(c.err, context.Canceled) || errors.Is(c.err, context.DeadlineExceeded)) && c.actual.Job.ID == "" {
			return nil
		}
	}
	return errUncertain
}

func (e *engine) exchange(ctx context.Context, in, reply *os.File) (bool, error) {
	readCtx, stopReads := context.WithCancel(ctx)
	requests, readerDone := readCommands(readCtx, in)
	defer func() {
		stopReads()
		_ = in.Close()
		<-readerDone
	}()
	return e.serve(ctx, requests, func(r receipt) error { return writeReply(ctx, reply, r) })
}

// serve has exactly one stdout caller and at most one private async Run.
// No completed result is pushed into an unrelated response frame. The
// caller may close its Session only after this returns closeable=true.
func (e *engine) serve(ctx context.Context, requests <-chan inbound, send func(receipt) error) (bool, error) {
	var done <-chan completion
	var stop context.CancelFunc
	shutdown := func(cause error) (bool, error) {
		if done == nil {
			return true, cause
		}
		stop()
		timer := time.NewTimer(joinLimit)
		defer timer.Stop()
		select {
		case c := <-done:
			if err := e.complete(ctx, c, true); err != nil {
				return true, err
			}
			return true, cause
		case <-timer.C:
			// Do not block on Close's session mutex or report success.
			return false, errUncertain
		}
	}
	finish := func(c completion) error {
		stop()
		done, stop = nil, nil
		return e.complete(ctx, c, false)
	}
	var seq uint64 = 1
	for {
		// Prefer the durable terminal result over a flood of get frames.
		select {
		case c := <-done:
			if err := finish(c); err != nil {
				return true, err
			}
		default:
		}
		select {
		case <-ctx.Done():
			return shutdown(nil)
		case c := <-done:
			if err := finish(c); err != nil {
				return true, err
			}
		case request, ok := <-requests:
			if ctx.Err() != nil || !ok || request.err == io.EOF {
				return shutdown(nil)
			}
			if request.err != nil || request.command.Seq != seq || seq == 0 {
				return shutdown(errProtocol)
			}
			seq++
			cmdCtx, cancel := context.WithTimeout(ctx, requestLimit)
			a := e.act(cmdCtx, request.command)
			cancel()
			if err := send(a.reply); err != nil {
				if a.fatal != nil {
					return shutdown(a.fatal)
				}
				return shutdown(errProtocol)
			}
			if a.fatal != nil || a.quit {
				return shutdown(a.fatal)
			}
			if a.launch != nil {
				if done != nil {
					return shutdown(errUncertain)
				}
				if ctx.Err() != nil {
					return shutdown(nil)
				}
				// A matching, successfully delivered ACK is the only
				// start point. Lost ACKs never trigger a Run or a retry.
				runCtx, cancel := context.WithTimeout(ctx, runLimit)
				result := make(chan completion, 1)
				e.phase, done, stop = "running", result, cancel
				go func(approval staticjobs.Approval) {
					out, err := e.session.Run(runCtx, approval)
					result <- completion{actual: out, err: err}
				}(*a.launch)
			}
		}
	}
}
