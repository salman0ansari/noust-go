// SPDX-License-Identifier: AGPL-3.0-or-later

package deliveryworker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/release"
)

const Usage = `  noust-go delivery init-local --lab ABS --domain SITE.test --project-id N --environment-id N
  noust-go delivery work-local --lab ABS --domain SITE.test --project-id N --environment-id N
                     --expect ID|- --sha256 TREE --index-sha256 INDEX
  noust-go delivery recover-local --lab ABS --domain SITE.test --project-id N --environment-id N
`

const help = Usage + `
One foreground Linux amd64/arm64+cgo synthetic fixture, not a web worker.
Use a private owner-only /tmp/.../noust-delivery-NONCE lab with an owned
incoming directory. init-local creates new paired ledger/workspace siblings.
work-local uses separate private anonymous stdin/stdout pipes, pins one
source and stages it inactive. Only a matching explicit approve dispatches
an admitted job. recover-local reconciles an existing exact pair but offers
only status/get/quit; it cannot stage, submit, approve or cancel work.
No transport server, shell, host deploy, real database or automatic replay.
`

type configuration struct {
	mode, lab, domain, expect, tree, index string
	project, environment                   int64
}

var (
	labName    = regexp.MustCompile(`^noust-delivery-[A-Za-z0-9_-]{6,64}$`)
	domainName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
)

func parseArgs(args []string) (configuration, bool) {
	var c configuration
	if len(args) != 9 && len(args) != 15 {
		return c, false
	}
	mode := args[0]
	if (mode == "work-local" && len(args) != 15) ||
		((mode == "init-local" || mode == "recover-local") && len(args) != 9) ||
		(mode != "init-local" && mode != "work-local" && mode != "recover-local") {
		return c, false
	}
	values := map[string]string{}
	for i := 1; i < len(args); i += 2 {
		key, value := args[i], args[i+1]
		if value == "" || strings.HasPrefix(value, "--") || values[key] != "" {
			return c, false
		}
		switch key {
		case "--lab", "--domain", "--project-id", "--environment-id":
		case "--expect", "--sha256", "--index-sha256":
			if mode != "work-local" {
				return c, false
			}
		default:
			return c, false
		}
		values[key] = value
	}
	number := func(k string) (int64, bool) {
		v := values[k]
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == v
	}
	project, projectOK := number("--project-id")
	environment, envOK := number("--environment-id")
	lab, domain := values["--lab"], values["--domain"]
	if !projectOK || !envOK || len(domain) > 253 || !domainName.MatchString(domain) || len(lab) > 3900 ||
		!strings.HasPrefix(lab, "/tmp/") || filepath.Clean(lab) != lab || !labName.MatchString(filepath.Base(lab)) ||
		strings.ContainsAny(lab, "\x00\n\r\\") {
		return c, false
	}
	c = configuration{mode: mode, lab: lab, domain: domain, project: project, environment: environment}
	if mode == "work-local" {
		c.expect, c.tree, c.index = values["--expect"], values["--sha256"], values["--index-sha256"]
		check := c.expect
		if check == "-" {
			check = "20000101-000000-nogit"
			c.expect = ""
		}
		if !release.ValidCheckPins(check, c.tree, c.index) {
			return configuration{}, false
		}
	}
	return c, true
}

func Run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") ||
		len(args) == 2 && (args[0] == "init-local" || args[0] == "work-local" || args[0] == "recover-local") &&
			(args[1] == "--help" || args[1] == "-h" || args[1] == "help") {
		if _, err := fmt.Fprint(out, help); err != nil {
			return 1
		}
		return 0
	}
	c, ok := parseArgs(args)
	if !ok {
		fmt.Fprintln(stderr, "Invalid private delivery arguments. See 'noust-go delivery --help'.")
		return 2
	}
	if err := runLocal(ctx, c, out); err != nil {
		switch {
		case errors.Is(err, errInitReport):
			fmt.Fprintln(stderr, "Pair initialized but receipt unavailable. Inspect the private lab; do not initialize in place.")
		case errors.Is(err, errProtocol):
			fmt.Fprintln(stderr, "Private delivery protocol or transport failed.")
		case errors.Is(err, errUncertain):
			fmt.Fprintln(stderr, "Delivery outcome uncertain. Inspect the private fixture with explicit recover-local; do not replay approval.")
		default:
			fmt.Fprintln(stderr, "Private delivery fixture, pins or supported transport unavailable.")
		}
		return 1
	}
	return 0
}
