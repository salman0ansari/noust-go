// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/salman0ansari/noust-go/internal/manifest"
)

const manifestUsage = `  noust-go manifest validate - [--format=json|yaml] [--json]
  noust-go manifest plan - --empty [--format=json|yaml] [--check] [--json]
`

const manifestHelp = manifestUsage + `
Read one v1 document from stdin (1 MiB max). JSON is the default;
select --format=yaml explicitly. A parse error never retries another format.
--json selects the report format, not the input. No file access,
environment lookup, server connection or apply. Reports contain only
counts and a preview digest, not names or values.
--empty explicitly compares against an empty local inventory. Warnings
mean the preview is incomplete. --check exits 2 for planned changes or
1 if a no-change result is incomplete. This never checks a running server.
`

type manifestOptions struct {
	plan, json, check, yaml bool
}

func parseManifest(args []string) (manifestOptions, bool) {
	var o manifestOptions
	if len(args) < 2 || (args[0] != "validate" && args[0] != "plan") {
		return o, false
	}
	o.plan = args[0] == "plan"
	var stdin, empty, format bool
	for _, arg := range args[1:] {
		switch {
		case arg == "-" && !stdin:
			stdin = true
		case (arg == "--format=yaml" || arg == "--format=json") && !format:
			format = true
			o.yaml = arg == "--format=yaml"
		case arg == "--json" && !o.json:
			o.json = true
		case arg == "--empty" && o.plan && !empty:
			empty = true
		case arg == "--check" && o.plan && !o.check:
			o.check = true
		default:
			return o, false
		}
	}
	return o, stdin && o.plan == empty
}

// Keep the transport independent of both the inventory and the raw Plan.
// Field paths, targets, descriptions, warnings and unmanaged objects may
// contain operator-provided names, references or repository addresses.
type manifestValidation struct {
	Valid bool `json:"valid"`
	manifest.Summary
}

type manifestPreview struct {
	DryRun     bool           `json:"dry_run"`
	Inventory  string         `json:"inventory"`
	Digest     string         `json:"digest"`
	Counts     map[string]int `json:"counts"`
	Changes    int            `json:"changes"`
	Elevated   int            `json:"elevated"`
	Unverified int            `json:"unverified"`
	Warnings   int            `json:"warnings"`
	Unmanaged  int            `json:"unmanaged"`
	Complete   bool           `json:"complete"`
}

func previewCounts(plan manifest.Plan) manifestPreview {
	report := manifestPreview{
		DryRun: true, Inventory: "empty", Digest: plan.Digest, Counts: plan.Counts,
		Changes: len(plan.Actions), Warnings: len(plan.Warnings), Unmanaged: len(plan.Unmanaged),
	}
	for _, a := range plan.Actions {
		if a.Elevated {
			report.Elevated++
		}
		if a.Unverified {
			report.Unverified++
		}
	}
	report.Complete = report.Warnings == 0 && report.Unverified == 0
	return report
}

// This is the stdin of a one-shot command. Return on interruption even if
// a pipe's producer is still waiting to write or close. No file is opened.
func readCLIInput(ctx context.Context, in io.Reader, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type input struct {
		raw []byte
		err error
	}
	done := make(chan input, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(in, limit+1))
		done <- input{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		return result.raw, result.err
	}
}

func runManifest(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(out, manifestHelp)
		return 0
	}
	o, ok := parseManifest(args)
	if !ok {
		fmt.Fprintln(stderr, "Use 'noust-go manifest --help'. Only stdin validation and explicit empty-inventory plans are supported.")
		return 2
	}
	raw, err := readCLIInput(ctx, in, manifest.MaxBytes)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not read the manifest.")
		return 1
	}
	defer clear(raw)
	decode := manifest.ParseJSON
	if o.yaml {
		decode = manifest.ParseYAML
	}
	doc, err := decode(raw)
	if err != nil {
		var bad *manifest.FieldError
		if errors.As(err, &bad) {
			// FieldError.Error sanitizes key names. Never output bad.Field.
			fmt.Fprintln(stderr, "Invalid manifest:", bad.Error())
		} else {
			fmt.Fprintln(stderr, "Invalid manifest.")
		}
		return 1
	}
	var result any
	var message string
	exit := 0
	if o.plan {
		plan, err := doc.Preview(manifest.EmptyInventory())
		if err != nil {
			fmt.Fprintln(stderr, "Could not preview this manifest.")
			return 1
		}
		counts := previewCounts(plan)
		result = counts
		message = fmt.Sprintf("Empty local inventory (dry run): %d changes, %d elevated, %d unverified, %d warnings.\nDigest: %s", counts.Changes, counts.Elevated, counts.Unverified, counts.Warnings, counts.Digest)
		if !counts.Complete {
			message += "\nIncomplete preview. Some decisions require inventory or verification."
		}
		if o.check {
			switch {
			case counts.Changes > 0:
				exit = 2
			case !counts.Complete:
				exit = 1
			}
		}
	} else {
		s := doc.Summary()
		result = manifestValidation{true, s}
		message = fmt.Sprintf("Valid v%d: %d projects, %d applications, %d cron jobs, %d servers, %d placements, %d variables, %d unresolved references.", s.Version, s.Projects, s.Applications, s.Cron, s.Servers, s.Placements, s.Variables, s.References)
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Manifest operation cancelled.")
		return 1
	}
	if o.json {
		err = json.NewEncoder(out).Encode(result)
	} else {
		_, err = fmt.Fprintln(out, message)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Could not write the manifest report.")
		return 1
	}
	return exit
}
