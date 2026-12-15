// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux || !cgo

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "noust-deploy-fixture requires Linux and CGO. No fixture was opened.")
	os.Exit(1)
}
