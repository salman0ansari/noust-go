// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/siteplan"
)

const siteUsage = `  noust-go site plan-local --root ROOT --current ID --sha256 TREE --index-sha256 INDEX
                           --domain APP.test --project-id N --environment-id N
  noust-go site review-local --static-root DEMO --expect SNAPSHOT --root RELEASE
                             --app APP.test --team TEAM --project PROJECT --environment ENV
                             --current ID --sha256 TREE --index-sha256 INDEX
  noust-go site verify-local [same ten required options] --review -
  noust-go site backup-local [same ten required options] --review - --output NEW
`

const siteHelp = siteUsage + `
Linux only. Read one marked private release workspace as an ordinary user.
Supply the selected ID and independently checked lowercase SHA-256 digests.
plan-local uses a declared .test domain and owner IDs for a text-only plan.
review-local requires a separate pinned static demo and its exact recorded
owner. Save the review privately. For verify-local or backup-local, repeat
all ten options and supply the unchanged review on stdin (2 KiB max).
Re-review after any selection change, including rollback. The receipt is not authentication.
Only backup-local writes a file: an unsigned, unencrypted synthetic archive
in a fresh private directory at /tmp/.../noust-export-XXXXXX/site.tar.gz.
Use only trusted, non-sensitive test artifacts. No listeners, DNS, activation,
reloads, site installation or service changes.
`

type siteRequest struct {
	root, tree, index string
	facts             siteplan.Site
}

func siteID(raw string) int64 {
	n, err := strconv.ParseUint(raw, 10, 53) // exact through JavaScript's safe integer limit
	if err != nil || strconv.FormatUint(n, 10) != raw {
		return 0
	}
	return int64(n)
}

func siteDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// Require one value for every input, independent of flag order. Do not
// accept a raw document root, template, listen address, output path or URL.
func parseSite(args []string) (siteRequest, bool) {
	if len(args) != 15 || args[0] != "plan-local" {
		return siteRequest{}, false
	}
	flags := make(map[string]string, 7)
	for i := 1; i < len(args); i += 2 {
		k, v := args[i], args[i+1]
		switch k {
		case "--root", "--current", "--sha256", "--index-sha256", "--domain", "--project-id", "--environment-id":
		default:
			return siteRequest{}, false
		}
		if flags[k] != "" || v == "" || strings.HasPrefix(v, "--") {
			return siteRequest{}, false
		}
		flags[k] = v
	}
	req := siteRequest{
		root: flags["--root"], tree: flags["--sha256"], index: flags["--index-sha256"],
		facts: siteplan.Site{
			Owner:  siteplan.Owner{ProjectID: siteID(flags["--project-id"]), EnvironmentID: siteID(flags["--environment-id"])},
			Domain: flags["--domain"], ReleaseID: flags["--current"],
			Indexed: []siteplan.Directory{siteplan.Root}, Publish: siteplan.Root,
		},
	}
	return req, len(req.root) <= 4095 && filepath.IsAbs(req.root) && req.root != "/" && filepath.Clean(req.root) == req.root &&
		!strings.ContainsRune(req.root, 0) && siteDigest(req.tree) && siteDigest(req.index)
}

// The plan digest binds the declared site and rendered text, not the bytes
// of the release. Keep the two independent artifact pins visible alongside it.
type siteReport struct {
	LocalOnly   bool   `json:"local_only"`
	ScopeSource string `json:"scope_source"`
	SHA256      string `json:"sha256"`
	IndexSHA256 string `json:"index_sha256"`
	siteplan.Plan
}

func runSite(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") ||
		len(args) == 2 && args[0] == "plan-local" && (args[1] == "--help" || args[1] == "-h") {
		if _, err := io.WriteString(out, siteHelp); err != nil {
			return 1
		}
		return 0
	}
	req, ok := parseSite(args)
	plan, err := siteplan.Preview(req.facts)
	if !ok || err != nil {
		fmt.Fprintln(stderr, "Expected a complete static .test site plan request. See 'noust-go site --help'.")
		return 2
	}
	if ctx.Err() != nil || !selectedSite(ctx, req) || siteplan.Verify(req.facts, plan) != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not verify the selected private Linux fixture and both artifact pins.")
		return 1
	}
	report := siteReport{LocalOnly: true, ScopeSource: "caller_declaration", SHA256: req.tree, IndexSHA256: req.index, Plan: plan}
	data, err := json.Marshal(report)
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not prepare the local review.")
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write the local review.")
		return 1
	}
	return 0
}
