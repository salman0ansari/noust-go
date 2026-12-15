// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/salman0ansari/noust-go/internal/release"
)

const releaseCheckHelp = release.CheckUsage + `
Linux, ordinary user, one disposable private release. Supply the actual
selected ID and independently approved lowercase tree and index SHA-256.
Explicitly allow one private connection with --bind 127.0.0.1:0. GET checks
the delivered index bytes. --head checks headers without transferring a body.
Both print a JSON receipt only. No browser, persistent listener or changes.
`

type releaseCheckRequest struct {
	root, current, tree, index string
	head                       bool
}

// Whitelist exactly the fields suitable for display. Never serialize the
// workspace, approval, HTTP request, transport response or index itself.
type releaseCheckReceipt struct {
	LocalOnly   bool   `json:"local_only"`
	Method      string `json:"method"`
	Current     string `json:"current"`
	SHA256      string `json:"sha256"`
	IndexSHA256 string `json:"index_sha256"`
	IndexBytes  int64  `json:"index_bytes"`
}

func parseReleaseCheck(args []string) (releaseCheckRequest, bool) {
	var q releaseCheckRequest
	if len(args) != 10 && len(args) != 11 {
		return q, false
	}
	values := make(map[string]string, 5)
	for i := 0; i < len(args); i++ {
		k := args[i]
		switch k {
		case "--head":
			if q.head {
				return q, false
			}
			q.head = true
			continue
		case "--root", "--current", "--sha256", "--index-sha256", "--bind":
		default:
			return q, false
		}
		i++
		if i == len(args) || values[k] != "" || args[i] == "" || strings.HasPrefix(args[i], "--") {
			return q, false
		}
		values[k] = args[i]
	}
	q.root, q.current, q.tree, q.index = values["--root"], values["--current"], values["--sha256"], values["--index-sha256"]
	return q, values["--bind"] == "127.0.0.1:0" &&
		len(q.root) <= 4095 && filepath.IsAbs(q.root) && q.root != "/" && filepath.Clean(q.root) == q.root && !strings.ContainsRune(q.root, 0) &&
		release.ValidCheckPins(q.current, q.tree, q.index)
}

func runReleaseCheck(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		if n, err := io.WriteString(out, releaseCheckHelp); err != nil || n != len(releaseCheckHelp) {
			return 1
		}
		return 0
	}
	q, ok := parseReleaseCheck(args)
	if !ok {
		fmt.Fprintln(stderr, "Expected a complete private release check. See 'noust-go release check-local --help'.")
		return 2
	}
	receipt, ok := checkDelivery(ctx, q)
	if !ok || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Cannot verify delivery. Check the approved selection and local loopback access as an ordinary Linux user.")
		return 1
	}
	data, err := json.Marshal(receipt)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not prepare the release check receipt.")
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write the release check receipt.")
		return 1
	}
	return 0
}
