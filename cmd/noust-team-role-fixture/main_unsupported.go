// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "This offline team role fixture requires Linux.")
	os.Exit(1)
}
