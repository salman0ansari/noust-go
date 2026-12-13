// SPDX-License-Identifier: AGPL-3.0-or-later

// Command demo emits one fixed, non-sensitive test archive to redirected
// stdout. It accepts no paths or supplied content. See docs/go-backup-local.md.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/salman0ansari/noust-go/internal/backupgo"
)

func main() {
	info, err := os.Stdout.Stat()
	if len(os.Args) != 2 || os.Args[1] != "--stdout" || err != nil || info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintln(os.Stderr, "Use --stdout and redirect output to a new private file.")
		os.Exit(2)
	}
	const content = "first"
	id := backupgo.Identity{Domain: "demo.example.test", ID: "demo-example-test_20261213_140001", CreatedAt: "2026-12-13T14:00:01"}
	files := []backupgo.File{{Name: "index.html", Size: int64(len(content)), Contents: strings.NewReader(content)}}
	pin, err := backupgo.WriteStatic(context.Background(), os.Stdout, id, files)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Sample generation failed. Discard the incomplete output.")
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "Synthetic fixture: %d compressed bytes, SHA-256 %s\n", pin.SizeBytes, pin.Checksum)
}
