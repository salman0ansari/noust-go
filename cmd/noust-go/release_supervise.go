// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/salman0ansari/noust-go/internal/releasesupervisor"
)

const releaseSupervisorUsage = `  noust-go release supervise-local --root ROOT --current ID --sha256 TREE
                    --index-sha256 INDEX [--recover-on-failure]
`

const releaseSupervisorHelp = releaseSupervisorUsage + `
Run one owned held-release child under an ordinary Linux user. Start stopped.
Supply separate private anonymous stdin and stdout pipes. Send canonical
LF JSON: {"seq":1,"op":"status"} (start/status/stop/restart/quit).
Output is a receipt, not a service capability. By default it never retries.
Optional failure recovery permits at most two automatic attempts. No host
PID, service manager integration, or externally accessible controller.
`

func parseReleaseSupervise(args []string) (releaseCheckRequest, bool) {
	if len(args) != 8 {
		return releaseCheckRequest{}, false
	}
	for i := 0; i < len(args); i += 2 {
		switch args[i] {
		case "--root", "--current", "--sha256", "--index-sha256":
		default:
			return releaseCheckRequest{}, false
		}
	}
	bound := append(append([]string(nil), args...), "--bind", "127.0.0.1:0")
	return parseReleaseCheck(bound)
}

func runReleaseSupervise(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, releaseSupervisorHelp); err != nil || n != len(releaseSupervisorHelp) {
			return 1
		}
		return 0
	}
	recovery := len(args) > 0 && args[len(args)-1] == "--recover-on-failure"
	if recovery {
		args = args[:len(args)-1]
	}
	q, ok := parseReleaseSupervise(args)
	if !ok {
		fmt.Fprintln(stderr, "Expected exact private release pins. See 'noust-go release supervise-local --help'.")
		return 2
	}
	runner := releasesupervisor.Run
	if recovery {
		runner = releasesupervisor.RunWithFailureRecovery
	}
	if err := runner(ctx, releasesupervisor.Approval{Root: q.root, Current: q.current, Tree: q.tree, Index: q.index}, out); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
