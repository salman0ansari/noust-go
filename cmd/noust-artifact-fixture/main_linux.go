// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

// Command noust-artifact-fixture uses reviewed private build output in one
// new disconnected timed release rehearsal. It never opens a real service.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

const help = `Guarded, offline artifact selection rehearsal (Linux + CGO)

  noust-artifact-fixture plan    --root NEW --input -
  noust-artifact-fixture run     --root NEW --input - --expect PLAN_SHA256 --admit --rehearse-selection
  noust-artifact-fixture inspect --root ROOT --at UTC
  noust-artifact-fixture recover --root ROOT --at UTC

NEW is an absent noust-artifact-fixture-NAME directory under a private
owned /tmp parent. Input is <= 24 KiB JSON, in this field order (normal
whitespace allowed), with 1-2 distinct, previously prepared/reuse-reviewed
public static samples (<= 512 KiB each):

  {"schema":"noust-artifact-fixture/v1","start":"2026-12-15T00:00:00Z",
   "rollout":"enabled","server_freeze":null,"steps":[
    {"fixture":"/tmp/PRIVATE/noust-static-reuse-NAME","bundle":"/tmp/PRIVATE/noust-static-artifact-NAME",
     "build_review_sha256":"HEX","reuse_review_sha256":"HEX",
     "review_at":"2026-12-15T00:00:00Z","submit_at":"2026-12-15T00:00:00Z","run_at":"2026-12-15T00:00:00Z"}]}

An optional server_freeze is {"starts_at":"...Z","ends_at":null} or
has an explicit finite ends_at time. Rollout is "enabled" or "paused".
All clocks are explicit UTC and chronological. Source paths and command
text are never persisted. Inspect does not grant approval. Recover settles
only the existing record; it never reopens source or starts a new job.
No runtime execution, route, listener, production state or network.

Exit 0: reported clean result (including clear policy refusal), 1:
fixture/approval/output error, 2: malformed invocation/input, 3:
reconciliation required or paired evidence inconsistent.
`

var (
	usageErr = errors.New("invalid artifact rehearsal arguments; see --help")
	inputErr = errors.New("invalid bounded rehearsal input; use the documented JSON fields and order")
)

type explicit bool

func (p *explicit) IsBoolFlag() bool { return true }
func (p *explicit) String() string {
	if p != nil && bool(*p) {
		return "true"
	}
	return "false"
}
func (p *explicit) Set(s string) error {
	if s != "true" || bool(*p) {
		return usageErr
	}
	*p = true
	return nil
}

type options struct {
	mode, root, input, expect string
	at                        time.Time
	admit, selectInFixture    explicit
}

func arguments(argv []string) (options, error) {
	var q options
	if len(argv) == 0 || len(argv) == 1 && (argv[0] == "--help" || argv[0] == "-h" || argv[0] == "help") {
		return q, flag.ErrHelp
	}
	q.mode = argv[0]
	var at string
	fs := flag.NewFlagSet(q.mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	bind := func(k string, dst *string) {
		fs.Func(k, "", func(s string) error {
			if *dst != "" || s == "" {
				return usageErr
			}
			*dst = s
			return nil
		})
	}
	bind("root", &q.root)
	switch q.mode {
	case "plan", "run":
		bind("input", &q.input)
		if q.mode == "run" {
			bind("expect", &q.expect)
			fs.Var(&q.admit, "admit", "")
			fs.Var(&q.selectInFixture, "rehearse-selection", "")
		}
	case "inspect", "recover":
		bind("at", &at)
	default:
		return q, usageErr
	}
	err := fs.Parse(argv[1:])
	if errors.Is(err, flag.ErrHelp) {
		return q, flag.ErrHelp
	}
	if err != nil || fs.NArg() != 0 || q.root == "" ||
		(q.mode == "plan" || q.mode == "run") && q.input != "-" ||
		q.mode == "run" && (!staticbuild.ValidDigest(q.expect) || !bool(q.admit) || !bool(q.selectInFixture)) {
		return q, usageErr
	}
	q.at = staticjobs.ArtifactTime(at)
	if (q.mode == "inspect" || q.mode == "recover") && q.at.IsZero() {
		return q, usageErr
	}
	return q, nil
}

func readExercise(ctx context.Context, in io.Reader) (staticjobs.ArtifactExercise, error) {
	const limit = 24 << 10
	type outcome struct {
		raw []byte
		err error
	}
	if in == nil || ctx.Err() != nil {
		return staticjobs.ArtifactExercise{}, inputErr
	}
	done := make(chan outcome, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(in, limit+1))
		done <- outcome{raw, err}
	}()
	var r outcome
	select {
	case <-ctx.Done():
		return staticjobs.ArtifactExercise{}, inputErr
	case r = <-done:
	}
	defer clear(r.raw)
	if r.err != nil || len(r.raw) > limit || !utf8.Valid(r.raw) {
		return staticjobs.ArtifactExercise{}, inputErr
	}
	var ex staticjobs.ArtifactExercise
	if json.Unmarshal(r.raw, &ex) != nil || ex.Schema != staticjobs.ArtifactSchema {
		return staticjobs.ArtifactExercise{}, inputErr
	}
	var compact bytes.Buffer
	b, _ := json.Marshal(ex)
	// The documented key set/order and canonical string spelling exclude
	// extra, case-aliased, omitted or duplicate fields in every object.
	if json.Compact(&compact, r.raw) != nil || !bytes.Equal(b, compact.Bytes()) {
		return staticjobs.ArtifactExercise{}, inputErr
	}
	return ex, nil
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	q, err := arguments(args)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(out, help); err != nil {
			return 1
		}
		return 0
	}
	if err != nil || ctx == nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, usageErr)
		return 2
	}
	var ex staticjobs.ArtifactExercise
	if q.mode == "plan" || q.mode == "run" {
		ex, err = readExercise(ctx, in)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	var result any
	switch q.mode {
	case "plan":
		result, err = staticjobs.PlanArtifacts(ctx, q.root, ex)
	case "run":
		result, err = staticjobs.RunArtifacts(ctx, q.root, ex, staticjobs.ArtifactPermits{
			Plan: q.expect, Admit: bool(q.admit), RehearseSelection: bool(q.selectInFixture),
		})
	case "inspect":
		result, err = staticjobs.InspectArtifacts(ctx, q.root, q.at)
	case "recover":
		result, err = staticjobs.RecoverArtifacts(ctx, q.root, q.at)
	}
	status := 0
	switch {
	case errors.Is(err, staticjobs.ErrReconcile), errors.Is(err, jobqueue.ErrStore), errors.Is(err, jobqueue.ErrLab):
		status = 3
		result = struct {
			Schema string `json:"schema"`
			State  string `json:"state"`
		}{staticjobs.ArtifactSchema, "reconciliation_required_or_inconsistent"}
	case errors.Is(err, staticjobs.ErrArtifactInput):
		fmt.Fprintln(stderr, inputErr)
		return 2
	case err != nil:
		fmt.Fprintln(stderr, "Artifact rehearsal refused or incomplete. Inspect the exact fixture; do not retry at the same root.")
		return 1
	}
	if json.NewEncoder(out).Encode(result) != nil {
		fmt.Fprintln(stderr, "Could not write result; inspect before retrying.")
		return 1
	}
	return status
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}
