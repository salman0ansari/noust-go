// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import "strings"

// Only these upstream watch patterns can be emitted by Impact. A directory
// watch (dir/**) matches a descendant, never a sibling or the dir itself; a
// plain root-file watch also permits descendants as upstream's plain globs do.
func watchMatches(watch, path string) bool {
	if dir, ok := strings.CutSuffix(watch, "/**"); ok {
		return strings.HasPrefix(path, dir+"/")
	}
	return path == watch || strings.HasPrefix(path, watch+"/")
}

// ValidateChanges checks names only; no path is opened or resolved. The
// deliberately conservative ASCII subset excludes glob metacharacters, drive
// spellings, escapes, dot segments, whitespace and VCS administration paths.
func ValidateChanges(changed []string) error {
	if len(changed) == 0 || len(changed) > MaxChanges {
		return ErrChanges
	}
	seen := make(map[string]bool, len(changed))
	for _, path := range changed {
		if !safePath(path) || seen[path] {
			return ErrChanges
		}
		seen[path] = true
	}
	return nil
}

func safePath(path string) bool {
	if path == "" || len(path) > MaxPath {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		switch strings.ToLower(segment) {
		case "", ".", "..", ".git", ".hg", ".svn":
			return false
		}
		for i := 0; i < len(segment); i++ {
			if !plainRune(segment[i]) && segment[i] != '@' {
				return false
			}
		}
	}
	return true
}

func plainRune(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' ||
		b == '_' || b == '-' || b == '.'
}

func packageDir(path string) bool {
	if !safePath(path) || strings.Count(path, "/") >= maxDepth {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		switch segment {
		case "node_modules", ".turbo", ".next", "dist", "build", ".yarn":
			return false
		}
	}
	// Keep derived dir/** within the upstream watch pattern length.
	return len(path)+3 <= 300
}

func packageName(name string) bool {
	if len(name) > 214 || name == "" {
		return false
	}
	if name[0] == '@' {
		scope, pkg, ok := strings.Cut(name[1:], "/")
		return ok && namePart(scope) && namePart(pkg)
	}
	return namePart(name)
}

func namePart(value string) bool {
	if value == "" || value[0] == '.' || value[0] == '_' || value[0] == '-' {
		return false
	}
	for i := 0; i < len(value); i++ {
		if !plainRune(value[i]) {
			return false
		}
	}
	return true
}
