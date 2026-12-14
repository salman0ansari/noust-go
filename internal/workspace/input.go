// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrInput deliberately omits paths, underlying errors and file content.
var ErrInput = errors.New("expected a supported local pnpm workspace")

// ValidRoot checks only the spelling of an explicit local directory. Never
// clean, expand, resolve links in, or search upward from a supplied path.
func ValidRoot(root string) bool {
	if len(root) > 4095 || root == "/" || !filepath.IsAbs(root) ||
		filepath.Clean(root) != root || !utf8.ValidString(root) ||
		strings.IndexFunc(root, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(root, "/") {
		if vcs(part) {
			return false
		}
	}
	return true
}

func vcs(part string) bool {
	switch strings.ToLower(part) {
	case ".git", ".svn", ".hg", ".bzr", "_darcs":
		return true
	}
	return false
}

// Read extracts only the declarations needed for Impact. Supply a stable,
// local checkout: descriptor pinning does not make a multi-file snapshot.
// Never expose a partial inventory if a check fails.
func Read(ctx context.Context, root string) (Input, error) {
	if err := ctx.Err(); err != nil {
		return Input{}, err
	}
	if !ValidRoot(root) {
		return Input{}, ErrInput
	}
	in, err := readInput(ctx, root)
	if cancelled := ctx.Err(); cancelled != nil {
		return Input{}, cancelled
	}
	if err != nil || len(in.Packages) == 0 {
		return Input{}, ErrInput
	}
	return in, nil
}
