// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
)

const releaseServeUsage = `  noust-go release serve-local --root ROOT --current ID --sha256 TREE
                    --index-sha256 INDEX --bind 127.0.0.1:0 --cap-fd 3
`

const releaseServeHelp = releaseServeUsage + `
Linux ordinary-user foreground service for one explicitly approved private
static release. A private owned 0600 anonymous pipe (write end at fd 3,
distinct from stdout/stderr) receives one fresh credential. Stdout reports
readiness only to a separate supervisor pipe after verified HTTP delivery.
SIGTERM/SIGINT stop the service; restart by launching it again.
No deployment, browser renderer, system unit or public listener.
`

func parseReleaseServe(args []string) (releaseCheckRequest, bool) {
	if len(args) != 12 {
		return releaseCheckRequest{}, false
	}
	var check []string
	found := false
	for i := 0; i < len(args); i += 2 {
		if args[i] == "--cap-fd" {
			if found || args[i+1] != "3" {
				return releaseCheckRequest{}, false
			}
			found = true
		} else {
			check = append(check, args[i:i+2]...)
		}
	}
	if !found {
		return releaseCheckRequest{}, false
	}
	q, ok := parseReleaseCheck(check)
	return q, ok && !q.head
}

func runReleaseServe(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, releaseServeHelp); err != nil || n != len(releaseServeHelp) {
			return 1
		}
		return 0
	}
	q, ok := parseReleaseServe(args)
	if !ok {
		fmt.Fprintln(stderr, "Expected complete private service pins and --cap-fd 3. See 'noust-go release serve-local --help'.")
		return 2
	}
	if !serveLocalRelease(ctx, q, out) {
		fmt.Fprintln(stderr, "Private static service failed. Check the pins, inherited anonymous pipe and loopback access as an ordinary Linux user.")
		return 1
	}
	return 0
}

const releaseReloadUsage = `  noust-go release serve-reload-local --root ROOT --current ID --sha256 TREE
                    --index-sha256 INDEX --bind 127.0.0.1:0 --cap-fd 3
`

const releaseReloadHelp = releaseReloadUsage + `
Serve one verified captured generation, then accept explicit handoffs.
Linux ordinary user; inherited private capability pipe at fd 3 and a
distinct private supervisor control pipe (read end) at fd 4. Stdout sends
ready and handoff receipts. This command neither publishes nor edits releases.
`

func runReleaseReload(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		if n, err := io.WriteString(out, releaseReloadHelp); err != nil || n != len(releaseReloadHelp) {
			return 1
		}
		return 0
	}
	q, ok := parseReleaseServe(args)
	if !ok {
		fmt.Fprintln(stderr, "Expected complete private handoff pins and --cap-fd 3. See 'noust-go release serve-reload-local --help'.")
		return 2
	}
	if !serveReloadLocalRelease(ctx, q, out) {
		fmt.Fprintln(stderr, "Private static handoff service failed. Check the pins and inherited supervisor pipes.")
		return 1
	}
	return 0
}
