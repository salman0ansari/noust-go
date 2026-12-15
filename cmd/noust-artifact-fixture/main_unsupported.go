// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux || !cgo

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "This offline artifact fixture requires Linux and CGO.")
	os.Exit(1)
}
