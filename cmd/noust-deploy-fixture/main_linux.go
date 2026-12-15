// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

// Command noust-deploy-fixture rehearses guarded static selections on
// fixed local sample bytes. It does not supply the production noust CLI.
package main

import (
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

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

const usage = `Offline synthetic deployment rehearsal (Linux + CGO, ordinary user only)

  noust-deploy-fixture run     --root NEW --input -
  noust-deploy-fixture inspect --root ROOT --at UTC
  noust-deploy-fixture recover --root ROOT --at UTC

NEW must be a nonexisting noust-deploy-fixture-NAME directory below an
owner-private 0700 parent under /tmp. ROOT must be a sealed fixture created
by this command. Only built-in static samples are used. No host service,
network, real credentials, arbitrary source path or deploy command.

The v1 JSON input is bounded to 32 KiB, 32 windows and 12 steps:
  {"schema":"noust-deploy-fixture/v1","start":"2026-12-15T12:00:00Z",
   "rollout":"enabled","windows":[],
   "steps":[{"artifact":"alpha","review_at":"2026-12-15T12:00:00Z",
             "submit_at":"2026-12-15T12:00:00Z","run_at":"2026-12-15T12:00:00Z"}]}

A window is {"id":1,"scope":"server","starts_at":"...Z","ends_at":null}
or scope "app" for the single synthetic .test app. Explicit UTC times,
chronological steps, alpha/beta artifacts and enabled/paused rollout only.
A policy refusal is recorded in the JSON result and does not retry the step.
Inspect is non-mutating. Recover only reconciles exact recorded evidence,
never starts work. Its --at is only for read-back after reconciliation.
Exit 0: completed/clean, 1: fixture or output error, 2: usage/input error,
3: fixture requires reconciliation or evidence is inconsistent.
`

const (
	cleanState   = "clean"
	pendingState = "reconciliation_required_or_inconsistent"
)

var errUsage = errors.New("invalid fixture command or flags")

type options struct {
	mode, root string
	at         time.Time
}

type stepReport struct {
	JobID     string                     `json:"job_id"`
	Artifact  string                     `json:"artifact"`
	Result    string                     `json:"result"`
	Phase     string                     `json:"phase"`
	At        time.Time                  `json:"at"`
	Policy    *jobqueue.TimedObservation `json:"policy,omitempty"`
	JobStatus jobqueue.Status            `json:"job_status,omitempty"`
	Selected  *release.Proof             `json:"selected,omitempty"`
}

type report struct {
	Schema      string                     `json:"schema"`
	FixtureOnly bool                       `json:"fixture_only"`
	Operation   string                     `json:"operation"`
	State       string                     `json:"state"`
	Policy      *jobqueue.TimedObservation `json:"policy,omitempty"`
	Selected    *release.Proof             `json:"selected,omitempty"`
	Steps       []stepReport               `json:"steps,omitempty"`
	History     []jobqueue.Job             `json:"history,omitempty"`
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(status)
}

func arguments(args []string) (options, error) {
	var q options
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		return q, flag.ErrHelp
	}
	q.mode = args[0]
	var input, at string
	flags := flag.NewFlagSet(q.mode, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bind := func(key string, dst *string) {
		flags.Func(key, "", func(val string) error {
			if *dst != "" || val == "" {
				return errUsage
			}
			*dst = val
			return nil
		})
	}
	bind("root", &q.root)
	switch q.mode {
	case "run":
		bind("input", &input)
	case "inspect", "recover":
		bind("at", &at)
	default:
		return q, errUsage
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return q, flag.ErrHelp
	} else if err != nil {
		return q, errUsage
	}
	q.at = parseTime(at)
	if flags.NArg() != 0 || !permittedRoot(q.root) ||
		q.mode == "run" && input != "-" || q.mode != "run" && q.at.IsZero() {
		return q, errUsage
	}
	return q, nil
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	q, err := arguments(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprint(out, usage)
		if err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err, "- see --help")
		return 2
	}
	if ctx == nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Fixture command cancelled.")
		return 1
	}
	var sc scenario
	if q.mode == "run" {
		sc, err = readScenario(in)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Fixture command cancelled.")
		return 1
	}
	root, err := holdRoot(q.root, q.mode == "run")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer root.Close()
	r := report{Schema: schema, FixtureOnly: true, Operation: q.mode}
	if q.mode == "run" {
		err = rehearse(ctx, root, sc, &r)
	} else {
		err = openAndInspect(ctx, root, q, &r)
	}
	code := 0
	if errors.Is(err, staticjobs.ErrReconcile) || errors.Is(err, jobqueue.ErrStore) || errors.Is(err, jobqueue.ErrLab) {
		// Do not present tentative or stale current selection as a fact.
		r.State, r.Selected, r.Policy, r.History = pendingState, nil, nil, nil
		code = 3
	} else if err != nil {
		// Never include raw paths, input strings, or SQLite diagnostics.
		fmt.Fprintln(stderr, "Fixture operation did not complete. Inspect the named fixture before retrying.")
		return 1
	}
	if err := json.NewEncoder(out).Encode(r); err != nil {
		fmt.Fprintln(stderr, "Fixture result could not be written. Inspect before retrying.")
		return 1
	}
	return code
}

func openAndInspect(ctx context.Context, root *labRoot, q options, r *report) (err error) {
	f, err := root.fixture()
	if err != nil {
		return err
	}
	// Neither operation is allowed to sample the guard. Even a mistaken
	// future call to that clock fails closed rather than sampling wall time.
	unavailable := func() time.Time { return time.Time{} }
	if q.mode == "recover" {
		if err := staticjobs.RecoverTimed(ctx, f, unavailable); err != nil {
			return err
		}
	}
	s, err := staticjobs.OpenTimed(ctx, f, unavailable)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return fillStatus(ctx, s, q.at, r)
}

func fillStatus(ctx context.Context, s *staticjobs.TimedSession, at time.Time, r *report) error {
	observed, err := s.ObservePolicy(ctx, at)
	if err != nil {
		return err
	}
	selected, err := s.Inspect(ctx)
	if err != nil {
		return err
	}
	history, err := s.History(ctx, maxSteps+4)
	if err != nil {
		return err
	}
	r.Policy, r.History, r.State = &observed, history, cleanState
	if selected.Current != "" {
		r.Selected = &selected
	}
	return nil
}

func rehearse(ctx context.Context, root *labRoot, sc scenario, r *report) (err error) {
	if err := root.createSources(); err != nil {
		return err
	}
	at := sc.start
	clock := func() time.Time { return at }
	f, err := root.fixture()
	if err != nil {
		return err
	}
	if err := staticjobs.InitTimed(ctx, f, sc.policy, clock); err != nil {
		return err
	}
	// Partial initializations never get the outer completion marker.
	if err := root.publishMarker(); err != nil {
		return err
	}
	session, err := staticjobs.OpenTimed(ctx, f, clock)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close()) }()
	for i, step := range sc.steps {
		proof, err := executeStep(ctx, session, root, &at, step, i+1)
		if err != nil {
			return err
		}
		r.Steps = append(r.Steps, proof)
	}
	return fillStatus(ctx, session, sc.steps[len(sc.steps)-1].execute, r)
}

func executeStep(ctx context.Context, s *staticjobs.TimedSession, root *labRoot, at *time.Time, step step, n int) (stepReport, error) {
	r := stepReport{JobID: fmt.Sprintf("%08x", n), Artifact: step.artifact, Phase: "review"}
	builtIn, err := root.source(step.artifact)
	if err != nil {
		return stepReport{}, err
	}
	*at = step.review
	exact := samples[step.artifact]
	staged, err := s.StagePinned(ctx, builtIn, exact.tree, exact.index)
	if err != nil {
		return stepReport{}, err
	}
	p := staged.Artifact()
	if p.SHA256 != exact.tree || p.IndexSHA256 != exact.index {
		return stepReport{}, release.ErrSelection
	}
	review, err := s.Review(ctx, r.JobID, staged)
	if err != nil {
		return refused(ctx, s, r, *at, err)
	}

	r.Phase = "submit"
	*at = step.submit
	i := review.Intent()
	_, err = s.Submit(ctx, review, staticjobs.TimedAdmission{Approved: true, Intent: i})
	if err != nil {
		return refused(ctx, s, r, *at, err)
	}

	r.Phase = "run"
	*at = step.execute
	out, err := s.Run(ctx, staticjobs.TimedApproval{Approved: true, Intent: i})
	if err != nil {
		r.JobStatus = out.Job.Status
		return refused(ctx, s, r, *at, err)
	}
	observation, err := s.ObservePolicy(ctx, *at)
	if err != nil {
		return stepReport{}, err
	}
	r.Result, r.At, r.Policy, r.JobStatus, r.Selected = "selected", *at, &observation, out.Job.Status, &out.Proof
	return r, nil
}

func refused(ctx context.Context, s *staticjobs.TimedSession, r stepReport, at time.Time, cause error) (stepReport, error) {
	if errors.Is(cause, staticjobs.ErrReconcile) {
		return stepReport{}, cause
	}
	switch {
	case errors.Is(cause, jobqueue.ErrPolicyFrozen):
		r.Result = "frozen"
	case errors.Is(cause, jobqueue.ErrPolicyPaused):
		r.Result = "paused"
	case errors.Is(cause, jobqueue.ErrPolicyStale):
		r.Result = "stale_review"
	default:
		return stepReport{}, cause
	}
	p, err := s.ObservePolicy(ctx, at)
	if err != nil {
		return stepReport{}, err
	}
	r.At, r.Policy = at, &p
	return r, nil
}
