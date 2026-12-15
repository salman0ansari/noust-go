// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/salman0ansari/noust-go/internal/workspace"
)

const workspaceUsage = `  noust-go workspace impact ROOT --changed REL [--changed REL ...] --json
`

const workspaceHelp = workspaceUsage + `
Preview which applications in a local pnpm workspace watch the supplied paths.
Use an absolute, clean root, one or more relative paths, and explicit --json.
Paths are caller-provided labels: they are not opened and need not exist.
Supported pnpm/Turborepo descriptors are read as data on Linux. Nothing
runs, contacts a service, opens a snapshot or changes the repository.
See docs/go-workspace-impact.md for supported inputs and limitations.
`

type workspaceOptions struct {
	root    string
	changed []string
}

func parseWorkspaceImpact(args []string) (workspaceOptions, bool) {
	var o workspaceOptions
	if len(args) < 5 || args[0] != "impact" || !workspace.ValidRoot(args[1]) {
		return o, false
	}
	o.root = args[1]
	var jsonRequested bool
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--json":
			if jsonRequested {
				return o, false
			}
			jsonRequested = true
		case "--changed":
			i++
			if i == len(args) || strings.HasPrefix(args[i], "-") || len(o.changed) == workspace.MaxChanges {
				return o, false
			}
			o.changed = append(o.changed, args[i])
		default:
			return o, false
		}
	}
	return o, jsonRequested && workspace.ValidateChanges(o.changed) == nil
}

func runWorkspace(ctx context.Context, args []string, out, stderr io.Writer) int {
	help := len(args) == 1 || len(args) == 2 && args[0] == "impact"
	if help && (args[len(args)-1] == "--help" || args[len(args)-1] == "-h") {
		return writeWorkspace(out, stderr, []byte(workspaceHelp))
	}
	o, ok := parseWorkspaceImpact(args)
	if !ok {
		fmt.Fprintln(stderr, "Invalid workspace impact arguments. See 'noust-go workspace impact --help'.")
		return 2
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Workspace impact was cancelled.")
		return 1
	}
	in, err := workspace.Read(ctx, o.root)
	if err != nil {
		// Never include manifest content, caller paths or adapter internals.
		fmt.Fprintln(stderr, "Could not read an unambiguous, supported local pnpm workspace.")
		return 1
	}
	report, err := workspace.Impact(ctx, in, o.changed)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not preview workspace impact.")
		return 1
	}
	response := struct {
		Scope   string `json:"scope"`
		Offline bool   `json:"offline"`
		workspace.Report
	}{
		Scope: "workspace_impact_preview", Offline: true, Report: report,
	}
	data, err := json.Marshal(response)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not prepare workspace impact output.")
		return 1
	}
	return writeWorkspace(out, stderr, append(data, '\n'))
}

func writeWorkspace(out, stderr io.Writer, data []byte) int {
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write workspace impact output.")
		return 1
	}
	return 0
}
