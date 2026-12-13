// SPDX-License-Identifier: AGPL-3.0-or-later

// Package release implements a private, local static-release rehearsal. It
// neither opens a Noust installation nor runs anything from a release.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

const Usage = `  noust-go release init --root NEW
  noust-go release plan --root ROOT --source DIR [--commit HEX]
  noust-go release stage --root ROOT --source DIR --sha256 DIGEST [--commit HEX]
  noust-go release verify --root ROOT --id ID
  noust-go release activate --root ROOT --id ID
  noust-go release rollback --root ROOT [--id ID]
  noust-go release status --root ROOT
`

const help = Usage + `
Linux only. Use a new disposable directory and an owned, prebuilt static
directory with a nonempty index.html. All paths must be absolute and disjoint.
Review plan.sha256 before pinning it for stage. Use stage.id, not plan.id.
No builds, hooks, process or network probes, production data, or pruning.
`

type request struct {
	op, root, source, commit, digest, id string
}

var (
	commitRE = regexp.MustCompile("^[a-f0-9]{7,64}$")
	digestRE = regexp.MustCompile("^[a-f0-9]{64}$")
	idRE     = regexp.MustCompile(`^([0-9]{8}-[0-9]{6})-([a-f0-9]{7}|nogit)(?:-([1-9][0-9]{0,5}))?$`)
)

const stampFormat = "20060102-150405"

func validID(id string) bool {
	if !idRE.MatchString(id) {
		return false
	}
	stamp, err := time.Parse(stampFormat, id[:15])
	return err == nil && stamp.Year() > 0
}

func parse(args []string) (request, error) {
	var q request
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return q, flag.ErrHelp
	}
	q.op = args[0]
	f := flag.NewFlagSet(q.op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	// Empty or repeated flags must never turn an explicit rollback into
	// an implicit one, or silently select a different root.
	bind := func(name string, dst *string) {
		f.Func(name, "", func(value string) error {
			if *dst != "" || value == "" {
				return errors.New("duplicate or empty flag")
			}
			*dst = value
			return nil
		})
	}
	bind("root", &q.root)
	switch q.op {
	case "init", "status":
	case "plan", "stage":
		bind("source", &q.source)
		bind("commit", &q.commit)
		if q.op == "stage" {
			bind("sha256", &q.digest)
		}
	case "verify", "activate", "rollback":
		bind("id", &q.id)
	default:
		return q, errors.New("unsupported release operation")
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return q, flag.ErrHelp
		}
		return q, errors.New("invalid or unsupported release flag")
	}
	if f.NArg() != 0 || q.root == "" ||
		((q.op == "stage" || q.op == "plan") && q.source == "") ||
		(q.op == "stage" && !digestRE.MatchString(q.digest)) ||
		(q.commit != "" && !commitRE.MatchString(q.commit)) ||
		((q.op == "verify" || q.op == "activate") && q.id == "") ||
		(q.id != "" && !validID(q.id)) {
		return q, errors.New("missing, duplicate or invalid release arguments")
	}
	return q, nil
}

// Run receives only the arguments following "release".
func Run(ctx context.Context, args []string, out, stderr io.Writer) int {
	q, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, help)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err, "- see 'noust-go release --help'")
		return 2
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		fmt.Fprintln(stderr, "release requires an ordinary unprivileged user")
		return 1
	}
	result, err := execute(ctx, q)
	if err != nil {
		fmt.Fprintln(stderr, "release:", err)
		return 1
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		fmt.Fprintln(stderr, "result could not be written; check release status before retrying")
		return 1
	}
	return 0
}
