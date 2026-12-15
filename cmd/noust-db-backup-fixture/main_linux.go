// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

// Command noust-db-backup-fixture verifies a detached, sample-only plain
// pg_dump projection and rehearses typed data in a private anonymous DB.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/dbbackupfixture"
)

const help = `Offline PostgreSQL backup verification and COPY rehearsal (Linux + CGO)

  noust-db-backup-fixture seed     --output NEW_SAMPLE --encoding plain|gzip
  noust-db-backup-fixture verify   --root SAMPLE
  noust-db-backup-fixture rehearse --root SAMPLE --expect REVIEW_SHA256 --output NEW_REHEARSAL
  noust-db-backup-fixture readback --root REHEARSAL --expect RECEIPT_SHA256

Prepare a private 0700 parent underneath /tmp. Select fresh
noust-pg-backup-NAME and disjoint noust-pg-rehearsal-NAME directories.
Seed writes only the built-in synthetic sample. Verify checks the
metadata, exact bytes and the narrow plain pg_dump COPY shape. Rehearse
does not execute the dump: it loads only typed COPY rows into anonymous
SQLite with fixed prepared statements, verifies actual data, and emits
a small new snapshot and its receipt. Readback checks the exact receipt
and snapshot bytes without loading a database file or reopening the dump.

This does not run PostgreSQL, a service, arbitrary SQL or a program.
No real backups, storage, credentials, backups removed, or network.
A hash ensures consistency with the exact reviewed bytes, not authorship.
`

var usageError = errors.New("invalid database backup fixture command or flags; see --help")

type options struct {
	mode, root, output, encoding, expect string
}

func arguments(argv []string) (options, error) {
	var a options
	if len(argv) == 0 || len(argv) == 1 && (argv[0] == "help" || argv[0] == "-h" || argv[0] == "--help") {
		return a, flag.ErrHelp
	}
	a.mode = argv[0]
	f := flag.NewFlagSet(a.mode, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	bind := func(key string, dst *string) {
		f.Func(key, "", func(s string) error {
			if *dst != "" || s == "" {
				return usageError
			}
			*dst = s
			return nil
		})
	}
	switch a.mode {
	case "seed":
		bind("output", &a.output)
		bind("encoding", &a.encoding)
	case "verify":
		bind("root", &a.root)
	case "rehearse":
		bind("root", &a.root)
		bind("output", &a.output)
		bind("expect", &a.expect)
	case "readback":
		bind("root", &a.root)
		bind("expect", &a.expect)
	default:
		return a, usageError
	}
	if err := f.Parse(argv[1:]); errors.Is(err, flag.ErrHelp) {
		return a, flag.ErrHelp
	} else if err != nil {
		return a, usageError
	}
	if f.NArg() != 0 || a.mode != "seed" && a.root == "" ||
		(a.mode == "seed" || a.mode == "rehearse") && a.output == "" ||
		a.mode == "seed" && a.encoding != "plain" && a.encoding != "gzip" ||
		(a.mode == "rehearse" || a.mode == "readback") && !dbbackupfixture.ValidDigest(a.expect) {
		return a, usageError
	}
	return a, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	a, err := arguments(args)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(stdout, help); err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, usageError)
		return 2
	}
	if ctx == nil || ctx.Err() != nil {
		fmt.Fprintln(stderr, "Database fixture command cancelled.")
		return 1
	}
	var report any
	switch a.mode {
	case "seed":
		report, err = dbbackupfixture.Seed(ctx, a.output, a.encoding)
	case "verify":
		report, err = dbbackupfixture.Verify(ctx, a.root)
	case "rehearse":
		report, err = dbbackupfixture.Rehearse(ctx, a.root, a.expect, a.output)
	case "readback":
		report, err = dbbackupfixture.Readback(ctx, a.root, a.expect)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if json.NewEncoder(stdout).Encode(report) != nil {
		fmt.Fprintln(stderr, "Could not deliver the fixture result; do not retry into the same directory.")
		return 1
	}
	return 0
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}
