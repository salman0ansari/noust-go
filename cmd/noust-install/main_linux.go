// SPDX-License-Identifier: AGPL-3.0-or-later

// Command noust-install prepares an unprivileged, offline Go preview.
// It never invokes the payload, a package manager or a system service.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/salman0ansari/noust-go/internal/install"
)

const usage = `noust-install · private Linux preview, not a server installer

  install  --prefix NEW --binary FILE --sha256 PIN
  verify   --prefix DIR --sha256 PIN
  upgrade  --prefix DIR --expect CURRENT --binary FILE --sha256 PIN
  rollback --prefix DIR --expect CURRENT --sha256 PIN

Use clean absolute paths, a private (0700) parent and independently
verified lowercase SHA-256 pins. Never run as root. No binary is executed.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		if _, err := fmt.Fprint(out, usage); err != nil {
			return 1
		}
		return 0
	}
	r := install.Request{Action: args[0]}
	fs := flag.NewFlagSet(r.Action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	required := 0
	bind := func(name string, dest *string) {
		required++
		fs.Func(name, "", func(value string) error {
			if value == "" || *dest != "" {
				return errors.New("empty or duplicate flag")
			}
			*dest = value
			return nil
		})
	}
	bind("prefix", &r.Prefix)
	bind("sha256", &r.SHA256)
	switch r.Action {
	case "install", "verify", "upgrade", "rollback":
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if r.Action == "upgrade" || r.Action == "rollback" {
		bind("expect", &r.Expect)
	}
	if r.Action == "install" || r.Action == "upgrade" {
		bind("binary", &r.Binary)
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || fs.NFlag() != required {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err := install.Apply(r); err != nil {
		var pathErr *os.PathError
		var linkErr *os.LinkError
		if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
			err = errors.New("filesystem operation failed; verify the private prefix and inputs")
		}
		fmt.Fprintln(stderr, "noust-install:", err)
		return 1
	}
	if _, err := fmt.Fprintf(out, "sha256=%s binary=%q\n", r.SHA256, filepath.Join(r.Prefix, "bin", "noust-go")); err != nil {
		return 1
	}
	return 0
}
