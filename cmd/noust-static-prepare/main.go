// SPDX-License-Identifier: AGPL-3.0-or-later

// Command noust-static-prepare makes and verifies exact offline static
// artifacts without running commands or opening a Noust deployment.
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

	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

const help = `Native static artifact preparation (Linux, ordinary owner-private /tmp samples)

  noust-static-prepare plan    --root SOURCE [--operator -]
  noust-static-prepare prepare --root SOURCE --expect REVIEW_SHA256 --output NEW [--operator -]
  noust-static-prepare verify  --root ARTIFACT --expect REVIEW_SHA256
  noust-static-prepare reuse-plan  --root FIXTURE [--bundle ARTIFACT --build-expect REVIEW_SHA256] [--no-cache] [--operator -]
  noust-static-prepare reuse-stage --root FIXTURE --bundle ARTIFACT --build-expect REVIEW_SHA256 --expect REUSE_SHA256 --output NEW_STAGE [--no-cache] [--operator -]
  noust-static-prepare verify-stage --root STAGE --expect REUSE_SHA256

SOURCE is a detached exported sample tree, not .git or a live checkout.
A build-only noust.yaml or .noust.yaml may set base_directory and
publish_directory. An explicit operator build-only document (stdin, <=64 KiB)
replaces the project's whole block, even if empty. Repeat the same input in
prepare. A plan with external_steps_required cannot be prepared. No given
commands are executed; no runtime is fetched or probed.
NEW must be a fresh noust-static-artifact-NAME under a private /tmp directory,
disjoint from SOURCE. Only reviewed public sample bytes are copied, inside
payload/. The provenance record is written last; incomplete roots are never
adopted. A matching fingerprint verifies bytes, not publisher identity.

FIXTURE (noust-static-reuse-NAME) holds candidate/, optional active/, and
private runtime.json of explicitly supplied synthetic version observations.
Reuse compares lock bytes and runtime stamps; it never opens a package cache,
executes a runtime, or copies dependencies. Only a separately prepared
bundle with the exact reviewed candidate output can stage. NEW_STAGE
(noust-static-stage-NAME) is a fresh separate root, never selected/served.
`

var usageError = errors.New("invalid static artifact command or flags")

type args struct {
	mode, root, expect, target, operator string
	bundle, buildExpect                  string
	noCache                              noCacheFlag
}

type noCacheFlag bool

func (n *noCacheFlag) IsBoolFlag() bool { return true }
func (n *noCacheFlag) String() string {
	if n != nil && bool(*n) {
		return "true"
	}
	return "false"
}
func (n *noCacheFlag) Set(v string) error {
	if bool(*n) || v != "true" {
		return usageError
	}
	*n = true
	return nil
}

func arguments(raw []string) (args, error) {
	var a args
	if len(raw) == 0 || len(raw) == 1 && (raw[0] == "--help" || raw[0] == "-h" || raw[0] == "help") {
		return a, flag.ErrHelp
	}
	a.mode = raw[0]
	f := flag.NewFlagSet(a.mode, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	bind := func(k string, to *string) {
		f.Func(k, "", func(v string) error {
			if *to != "" || v == "" {
				return usageError
			}
			*to = v
			return nil
		})
	}
	bind("root", &a.root)
	switch a.mode {
	case "plan":
		bind("operator", &a.operator)
	case "prepare":
		bind("operator", &a.operator)
		bind("expect", &a.expect)
		bind("output", &a.target)
	case "verify", "verify-stage":
		bind("expect", &a.expect)
	case "reuse-plan", "reuse-stage":
		bind("bundle", &a.bundle)
		bind("build-expect", &a.buildExpect)
		bind("operator", &a.operator)
		f.Var(&a.noCache, "no-cache", "")
		if a.mode == "reuse-stage" {
			bind("expect", &a.expect)
			bind("output", &a.target)
		}
	default:
		return a, usageError
	}
	if err := f.Parse(raw[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return a, flag.ErrHelp
		}
		return a, usageError
	}
	preview := a.mode == "plan" || a.mode == "reuse-plan"
	write := a.mode == "prepare" || a.mode == "reuse-stage"
	if f.NArg() != 0 || a.root == "" || a.operator != "" && a.operator != "-" ||
		!preview && !staticbuild.ValidDigest(a.expect) || write && a.target == "" ||
		(a.bundle == "") != (a.buildExpect == "") ||
		a.buildExpect != "" && !staticbuild.ValidDigest(a.buildExpect) ||
		a.mode == "reuse-stage" && a.bundle == "" {
		return a, usageError
	}
	return a, nil
}

func run(ctx context.Context, raw []string, in io.Reader, out, stderr io.Writer) int {
	a, err := arguments(raw)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(out, help); err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err, "- see --help")
		return 2
	}
	var operator []byte
	if a.operator == "-" {
		if in == nil {
			fmt.Fprintln(stderr, "Expected a bounded operator document on stdin.")
			return 2
		}
		operator, err = io.ReadAll(io.LimitReader(in, staticbuild.MaxDocument+1))
		if err != nil || len(operator) > staticbuild.MaxDocument {
			fmt.Fprintln(stderr, "Expected a bounded operator document on stdin.")
			return 2
		}
	}
	input := staticbuild.ReuseInput{
		Root: a.root, Bundle: a.bundle, BuildReview: a.buildExpect, Operator: operator, NoCache: bool(a.noCache),
	}
	var result any
	switch a.mode {
	case "plan":
		result, err = staticbuild.Inspect(ctx, a.root, operator)
	case "prepare":
		result, err = staticbuild.Prepare(ctx, a.root, operator, a.expect, a.target)
	case "verify":
		result, err = staticbuild.Verify(ctx, a.root, a.expect)
	case "reuse-plan":
		result, err = staticbuild.PlanReuse(ctx, input)
	case "reuse-stage":
		result, err = staticbuild.StageReuse(ctx, input, a.expect, a.target)
	case "verify-stage":
		result, err = staticbuild.VerifyStagedReuse(ctx, a.root, a.expect)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		fmt.Fprintln(stderr, "Could not write the artifact result. Verify the output before retrying.")
		return 1
	}
	return 0
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}
