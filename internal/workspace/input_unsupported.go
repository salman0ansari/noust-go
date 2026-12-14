//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import "context"

// Do not fall back to path-based traversal on other systems.
func readInput(context.Context, string) (Input, error) { return Input{}, ErrInput }
