// SPDX-License-Identifier: AGPL-3.0-or-later

// Package edit implements a local, explicitly initialized offline workspace.
// It has no HTTP handler, service client, production path or credential source.
package edit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

const Usage = schemaCheckUsage + trialUsage + moveTrialUsage + `  noust-go snapshot rehearse --from /absolute/snapshot.db --sha256 SHA
  noust-go snapshot upgrade-copy --root ABSENT --from /absolute/snapshot.db --sha256 SHA
                  [--profile synthetic-v17-owners]
  noust-go snapshot demo --root NEW [--profile static]
  noust-go snapshot init --root ROOT --from /absolute/snapshot.db --sha256 SHA
  noust-go snapshot status --root ROOT
  noust-go snapshot edit --root ROOT --expect SHA -- CHANGE
  noust-go snapshot rollback --root ROOT --expect SHA --to BACKUP_SHA
`

const help = Usage + `
Use an ordinary Linux account. schema-check builds and checks the reference
schema in private memory only. It never reads or writes a database file.
trial uses a separate fresh memory store to register one synthetic .test
app and primary name. move-trial moves a sample app and then reverses
the move. Neither saves data. demo uses fictional teams on disk.
Other commands use a closed, disposable copy only.
rehearse checks a pinned standalone schema 16–18 copy in memory and
discards the result. It never creates a workspace or installs an upgrade.
upgrade-copy creates a sealed v18 SQLite copy from a pinned v15, v16
or v17 synthetic fixture. The separate trailing profile permits bounded
trusted v17 owner-only copies (0400, at most 8 MiB). No live database
or installation.
Use a private 0700 directory, a 0400 or 0600 snapshot.db, no sidecars,
no journal in WAL mode, and at most 32 MiB. Imports require v18.
ROOT must be an absolute new path in an owner-private directory.
SHA is a lowercase SHA-256 digest; use the reported sha256 for --expect.
For imported workspaces, only the local copy can change:

  app tag add|remove DOMAIN TAG...
  app tag set DOMAIN [TAG...]                 no tags clears this set
  team rename TEAM NAME
  project rename PROJECT NAME [--team TEAM]
  environment rename ENV NAME [--team TEAM] [--project PROJECT]

Demo only: create a project (includes a Production label) or an
environment, or rename either with ALL owner flags supplied:

  project create NAME --team TEAM --slug SLUG
  environment create NAME --team TEAM --project PROJECT --slug SLUG

Only a fresh demo initialized with --profile static also accepts:
  app create DOMAIN --type static --team TEAM --project PROJECT --environment ENV
This records a .test app and its primary name only. It does not deploy,
serve, create DNS entries, or enable TLS. No upgrade from other profiles.

Use these as CHANGE after "snapshot edit --root ROOT --expect SHA --".
Demo labels do not provision resources or grant permissions.
This workflow does not read NOUST_DATA_DIR, a token or a live account.
See internal/edit/README.md for backup and rollback limits.
`

var (
	errDomain     = errors.New("application domain is already reserved in the static demo")
	errStatic     = errors.New("app creation requires a new snapshot demo initialized with --profile static")
	errDuplicate  = errors.New("project or environment slug already exists under that owner")
	errDemo       = errors.New("expected a valid synthetic demo workspace and a fully scoped project or environment change")
	errPath       = errors.New("expected private, owned offline files and directories, without links or extra entries")
	errLocked     = errors.New("this snapshot workspace is busy")
	errVersion    = errors.New("expected an intact Noust v18 snapshot with editable metadata tables")
	errPin        = errors.New("snapshot digest changed or backup does not match; review status before retrying")
	errQuota      = errors.New("offline workspace size or backup limit reached; start a new workspace")
	errDurability = errors.New("the working copy switched but its directory sync failed; check status")
	errPublish    = errors.New("could not prepare the private offline copy")
)

type request struct {
	static                    bool
	op, root, source, pin, to string
	edit                      change
}

type report struct {
	Profile   string   `json:"profile,omitempty"`
	Demo      bool     `json:"demo,omitempty"`
	Operation string   `json:"operation"`
	SHA       string   `json:"sha256"`
	Original  string   `json:"original_sha256"`
	Previous  string   `json:"previous_sha256,omitempty"`
	Backups   []string `json:"backups"`
	Result    any      `json:"result,omitempty"`
}

func digest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func pathArgument(s string) bool {
	return filepath.IsAbs(s) && s != "/" && len(s) < 4000 && filepath.Clean(s) == s && !strings.ContainsAny(s, "\x00\n\r")
}

func parse(args []string) (request, error) {
	if len(args) < 3 {
		return request{}, errArguments
	}
	r := request{op: args[0]}
	opt := map[string]string{}
	a := args[1:]
	for len(a) > 0 && a[0] != "--" {
		if len(a) < 2 || opt[a[0]] != "" || a[1] == "" {
			return request{}, errArguments
		}
		opt[a[0]] = a[1]
		a = a[2:]
	}
	r.root = opt["--root"]
	if !pathArgument(r.root) || (r.op != "edit" && len(a) > 0) {
		return request{}, errArguments
	}
	switch r.op {
	case "init":
		r.source, r.pin = opt["--from"], opt["--sha256"]
		if len(opt) != 3 || !pathArgument(r.source) || filepath.Base(r.source) != "snapshot.db" || !digest(r.pin) {
			return request{}, errArguments
		}
	case "demo":
		if len(opt) == 2 && opt["--profile"] == "static" {
			r.static = true
		} else if len(opt) != 1 {
			return request{}, errArguments
		}
	case "status":
		if len(opt) != 1 {
			return request{}, errArguments
		}
	case "edit":
		r.pin = opt["--expect"]
		if len(opt) != 2 || !digest(r.pin) || len(a) < 2 {
			return request{}, errArguments
		}
		var err error
		r.edit, err = parseChange(a[1:])
		if err != nil {
			return request{}, errArguments
		}
	case "rollback":
		r.pin, r.to = opt["--expect"], opt["--to"]
		if len(opt) != 3 || !digest(r.pin) || !digest(r.to) {
			return request{}, errArguments
		}
	default:
		return request{}, errArguments
	}
	return r, nil
}

// Run returns 2 for usage errors and 1 for a refused or failed operation.
// Do not expose raw database, path, input or file contents on errors.
func Run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(out, help)
		return 0
	}
	if args[0] == "schema-check" {
		return schemaCheck(ctx, args[1:], out, stderr)
	}
	if args[0] == "trial" {
		return registrationTrial(ctx, args[1:], out, stderr)
	}
	if args[0] == "move-trial" {
		return moveTrial(ctx, args[1:], out, stderr)
	}
	if args[0] == "rehearse" {
		if len(args) == 5 {
			first, second := args[1:3], args[3:5]
			if first[0] == "--sha256" {
				first, second = second, first
			}
			if first[0] == "--from" && second[0] == "--sha256" && pathArgument(first[1]) && filepath.Base(first[1]) == "snapshot.db" && digest(second[1]) {
				return rehearsal(ctx, first[1], second[1], out, stderr)
			}
		}
		fmt.Fprintln(stderr, "Use 'noust-go snapshot rehearse --from /absolute/snapshot.db --sha256 SHA'.")
		return 2
	}
	if args[0] == "upgrade-copy" {
		options, owners := upgradeCopyOptions(args[1:])
		if root, source, pin, ok := parseUpgradeCopy(options); ok {
			return upgradeCopyCLI(ctx, root, source, pin, owners, out, stderr)
		}
		fmt.Fprintln(stderr, "Use 'noust-go snapshot upgrade-copy --root ABSENT --from /absolute/snapshot.db --sha256 SHA'.")
		return 2
	}
	r, err := parse(args)
	if err == nil {
		var result report
		result, err = execute(ctx, r)
		if err == nil {
			if json.NewEncoder(out).Encode(result) != nil {
				fmt.Fprintln(stderr, "Result could not be written; check snapshot status.")
				return 1
			}
			return 0
		}
	}
	switch err {
	case errArguments:
		fmt.Fprintln(stderr, "Invalid snapshot arguments. See 'noust-go snapshot --help'.")
		return 2
	case errDomain, errStatic, errDuplicate, errDemo, errPath, errLocked, errVersion, errPin, errQuota, errDurability, errMissing, errMetadata, context.Canceled, context.DeadlineExceeded:
		fmt.Fprintln(stderr, err)
	default:
		fmt.Fprintln(stderr, errPublish)
	}
	return 1
}

func parseUpgradeCopy(args []string) (root, source, pin string, ok bool) {
	if len(args) != 6 {
		return "", "", "", false
	}
	for i := 0; i < len(args); i += 2 {
		k, v := args[i], args[i+1]
		switch {
		case k == "--root" && root == "" && pathArgument(v):
			root = v
		case k == "--from" && source == "" && pathArgument(v) && filepath.Base(v) == "snapshot.db":
			source = v
		case k == "--sha256" && pin == "" && digest(v):
			pin = v
		default:
			return "", "", "", false
		}
	}
	ok = filepath.Dir(root) == filepath.Dir(source) && root != source && !strings.HasPrefix(filepath.Base(root), ".")
	return
}

// The default parser still admits only its three option pairs. The one
// explicit profile may be supplied exactly once, as the trailing pair.
func upgradeCopyOptions(args []string) (options []string, ownerProfile bool) {
	if len(args) == 8 && args[6] == "--profile" && args[7] == "synthetic-v17-owners" {
		return args[:6], true
	}
	return args, false
}
