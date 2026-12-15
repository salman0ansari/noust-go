// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/edit"
	"github.com/salman0ansari/noust-go/internal/release"
)

const maxSiteReview = 2048

// Only explicit synthetic labels and reviewed identifiers are printable.
// Do not serialize paths, directory identities, the workspace, key or bytes.
type siteFacts struct {
	Version      int    `json:"version"`
	LocalOnly    bool   `json:"local_only"`
	Domain       string `json:"domain"`
	Team         string `json:"team"`
	Project      string `json:"project"`
	Environment  string `json:"environment"`
	InventorySHA string `json:"inventory_sha256"`
	Current      string `json:"current"`
	Tree         string `json:"sha256"`
	Index        string `json:"index_sha256"`
}

type siteReview struct {
	siteFacts
	IndexBytes int64  `json:"index_bytes"`
	Seal       string `json:"seal"`
}

type siteVerified struct {
	siteFacts
	IndexBytes int64 `json:"index_bytes"`
	Verified   bool  `json:"verified"`
}

type siteOptions struct {
	verify    bool
	output    string
	pin       edit.DemoPin
	owner     edit.StaticIdentity
	workspace release.PrivateWorkspace
	facts     siteFacts
}

// Neither path nor the desired binding is ever taken from the review.
func parseSiteBinding(args []string) (siteOptions, bool) {
	if len(args) != 21 && len(args) != 23 && len(args) != 25 {
		return siteOptions{}, false
	}
	backup := args[0] == "backup-local"
	verify := args[0] == "verify-local" || backup
	if !(args[0] == "review-local" && len(args) == 21 ||
		args[0] == "verify-local" && len(args) == 23 ||
		backup && len(args) == 25) {
		return siteOptions{}, false
	}
	values := make(map[string]string, 12)
	for i := 1; i < len(args); i += 2 {
		k, v := args[i], args[i+1]
		switch k {
		case "--static-root", "--expect", "--root", "--app", "--team", "--project", "--environment", "--current", "--sha256", "--index-sha256":
		case "--output":
			if !backup || !siteBackupPath(v) {
				return siteOptions{}, false
			}
		case "--review":
			if !verify || v != "-" {
				return siteOptions{}, false
			}
		default:
			return siteOptions{}, false
		}
		if v == "" || values[k] != "" || strings.HasPrefix(v, "--") {
			return siteOptions{}, false
		}
		values[k] = v
	}
	p := edit.DemoPin{Root: values["--static-root"], SHA256: values["--expect"]}
	root := values["--root"]
	app := edit.StaticIdentity{Domain: values["--app"], Team: values["--team"], Project: values["--project"], Environment: values["--environment"]}
	if !p.Valid() || !appshape.Creation(app).Valid() || !release.ValidCheckPins(values["--current"], values["--sha256"], values["--index-sha256"]) ||
		len(root) >= 4000 || !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root || strings.ContainsAny(root, "\x00\n\r") {
		return siteOptions{}, false
	}
	return siteOptions{verify: verify, output: values["--output"], pin: p, owner: app, workspace: release.PrivateWorkspace{Root: root},
		facts: siteFacts{Version: 1, LocalOnly: true, Domain: app.Domain, Team: app.Team, Project: app.Project, Environment: app.Environment,
			InventorySHA: p.SHA256, Current: values["--current"], Tree: values["--sha256"], Index: values["--index-sha256"]}}, true
}

// Read before taking any lock. Comparing the entire canonical encoding
// rejects extra fields, duplicate names, coercion and appended documents.
func readSiteProof(ctx context.Context, in io.Reader, facts siteFacts) (release.SiteProof, bool) {
	if in == nil {
		return release.SiteProof{}, false
	}
	raw, err := readCLIInput(ctx, in, maxSiteReview)
	defer clear(raw)
	var want siteReview
	if err != nil || ctx.Err() != nil || len(raw) > maxSiteReview || json.Unmarshal(raw, &want) != nil ||
		want.siteFacts != facts || want.IndexBytes < 1 || want.IndexBytes > 16<<20 || !siteDigest(want.Seal) {
		return release.SiteProof{}, false
	}
	canonical, err := json.Marshal(want)
	if err != nil || !bytes.Equal(bytes.TrimSuffix(raw, []byte("\n")), canonical) {
		return release.SiteProof{}, false
	}
	return release.SiteProof{IndexBytes: want.IndexBytes, Seal: want.Seal}, true
}

func runSiteBinding(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h" || args[1] == "help") {
		if n, err := io.WriteString(out, siteHelp); err != nil || n != len(siteHelp) {
			return 1
		}
		return 0
	}
	req, ok := parseSiteBinding(args)
	if !ok {
		fmt.Fprintln(stderr, "Expected explicit site, owner and release pins. See 'noust-go site --help'.")
		return 2
	}
	var proof release.SiteProof
	if req.verify {
		proof, ok = readSiteProof(ctx, in, req.facts)
		if !ok {
			fmt.Fprintln(stderr, "Expected the unchanged local site review and identical explicit pins.")
			return 1
		}
	}

	var tree release.SiteTree
	if req.output != "" {
		// Also clear a successful readback if the final ownership check
		// fails or the caller cancels before publication.
		defer tree.Clear()
	}

	// Fixed order: hold the verified static selection while checking the
	// second, independently locked release. No manifest or caller payload
	// can supply the hidden identity used for this comparison.
	err := req.pin.WithStaticOwner(ctx, req.owner, req.workspace.Root, func(identity string) error {
		f := req.facts
		binding := release.SiteBinding{
			Domain: f.Domain, Team: f.Team, Project: f.Project, Environment: f.Environment,
			InventorySHA256: f.InventorySHA, InventoryIdentity: identity, Current: f.Current, SHA256: f.Tree, IndexSHA256: f.Index,
		}
		if req.output != "" {
			var err error
			tree, err = req.workspace.ReadSiteTree(ctx, binding, proof)
			return err
		}
		if req.verify {
			return req.workspace.VerifySite(ctx, binding, proof)
		}
		var err error
		proof, err = req.workspace.ReviewSite(ctx, binding)
		return err
	})
	if err != nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Could not confirm the pinned static owner and selected release. Inspect both roots and review any changes.")
		return 1
	}
	if req.output != "" {
		// Neither root is locked now. Only the fully verified point-in-time
		// bytes, never a second path lookup for content, reach the archive.
		return exportSiteBackup(ctx, req, proof.IndexBytes, tree.Files, out, stderr)
	}
	var result any = siteReview{siteFacts: req.facts, IndexBytes: proof.IndexBytes, Seal: proof.Seal}
	if req.verify {
		result = siteVerified{siteFacts: req.facts, IndexBytes: proof.IndexBytes, Verified: true}
	}
	data, err := json.Marshal(result)
	if err != nil || ctx.Err() != nil || len(data)+1 > maxSiteReview {
		fmt.Fprintln(stderr, "Could not prepare the private site receipt.")
		return 1
	}
	data = append(data, '\n')
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(stderr, "Could not write the private site receipt.")
		return 1
	}
	return 0
}
