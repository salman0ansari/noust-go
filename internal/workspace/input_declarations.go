// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"bytes"
	"encoding/json"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	inputMaxFile    = 256 << 10
	inputTotalBytes = 4 << 20
	inputMaxEntries = 4096
	inputMaxRules   = 100
)

type selection struct {
	prefix, name string
	exclude      bool
}

// Parse only the deliberately small block-list grammar accepted by this
// preview. All hyphens must have the same indentation. No flow collections,
// tags, anchors, substitutions, multiline scalars or alternate declarations.
// A leading ! must be quoted: it would otherwise introduce a YAML tag.
func selections(raw []byte) ([]selection, error) {
	var rules []selection
	header, indent := false, -1
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, c := range line {
			if c < ' ' || c > '~' {
				return nil, ErrInput
			}
		}
		line, _, _ = strings.Cut(line, " #")
		line = strings.TrimRight(line, " ")
		if line == "" || line[0] == '#' {
			continue
		}
		if !header {
			if line != "packages:" {
				return nil, ErrInput
			}
			header = true
			continue
		}
		item := strings.TrimLeft(line, " ")
		if indent < 0 {
			indent = len(line) - len(item)
		}
		if len(rules) >= inputMaxRules || len(line)-len(item) != indent || !strings.HasPrefix(item, "- ") {
			return nil, ErrInput
		}
		item = strings.TrimLeft(item[2:], " ")
		if len(item) >= 2 && (item[0] == '"' || item[0] == '\'') && item[len(item)-1] == item[0] {
			item = item[1 : len(item)-1]
		} else if item == "" || strings.HasPrefix(item, "!") || strings.HasPrefix(item, "@") {
			return nil, ErrInput
		} else if !strings.Contains(item, "/") {
			// Ambiguous YAML scalars (true, 1, etc.) require quotes.
			switch strings.ToLower(item) {
			case "yes", "no", "on", "off", "true", "false", "null":
				return nil, ErrInput
			}
			if !('A' <= item[0] && item[0] <= 'Z' || 'a' <= item[0] && item[0] <= 'z') {
				return nil, ErrInput
			}
		}
		spec, exclude := strings.CutPrefix(item, "!")
		dir, leaf := path.Split(spec)
		dir = strings.TrimSuffix(dir, "/")
		if leaf == "*" {
			if dir == "" || !inputDirectory(dir+"/x") {
				return nil, ErrInput
			}
		} else if !inputDirectory(spec) {
			return nil, ErrInput
		}
		rules = append(rules, selection{prefix: dir, name: leaf, exclude: exclude})
	}
	if len(rules) == 0 {
		return nil, ErrInput
	}
	return rules, nil
}

func inputDirectory(dir string) bool {
	if !packageDir(dir) {
		return false
	}
	for _, component := range strings.Split(dir, "/") {
		if strings.HasPrefix(component, ".") || vcs(component) {
			return false
		}
	}
	return true
}

// Check duplicate keys at every level, including escaped keys, before
// selecting exact, case-sensitive field names. Keep pathological inputs
// bounded, even in fields that are not part of this preview.
func checkValue(d *json.Decoder, nesting int) error {
	if nesting > 32 {
		return ErrInput
	}
	tok, err := d.Token()
	if err != nil {
		return ErrInput
	}
	if s, ok := tok.(string); ok && strings.ContainsRune(s, utf8.RuneError) {
		return ErrInput
	}
	switch tok {
	case json.Delim('{'):
		keys := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok || keys[k] || strings.ContainsRune(k, utf8.RuneError) {
				return ErrInput
			}
			keys[k] = true
			if err := checkValue(d, nesting+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := checkValue(d, nesting+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}

// manifest never returns script text, version specifiers, or executable
// fields. The extra bool reports an explicit pnpm manager declaration.
func manifest(raw []byte, dir string) (Package, bool, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !utf8.Valid(raw) || checkValue(d, 0) != nil {
		return Package{}, false, ErrInput
	}
	var fields map[string]json.RawMessage
	if _, err := d.Token(); err != io.EOF || json.Unmarshal(raw, &fields) != nil || fields == nil || fields["workspaces"] != nil {
		return Package{}, false, ErrInput
	}
	hasManager := fields["packageManager"] != nil
	if hasManager {
		var manager string
		if json.Unmarshal(fields["packageManager"], &manager) != nil {
			return Package{}, false, ErrInput
		}
		managerName, version, pinned := strings.Cut(manager, "@")
		version, integrity, hashed := strings.Cut(version, "+")
		if managerName != "pnpm" || pinned && !namePart(version) || hashed && !namePart(integrity) {
			return Package{}, false, ErrInput
		}
	}
	p := Package{Directory: dir}
	if dir != "" {
		p.Name = path.Base(dir)
	}
	if field := fields["name"]; field != nil {
		var name string
		if json.Unmarshal(field, &name) != nil || !packageName(name) {
			return Package{}, false, ErrInput
		}
		p.Name = name
	}
	if dir != "" && !packageName(p.Name) {
		return Package{}, false, ErrInput
	}
	if main := fields["main"]; main != nil {
		var s string
		if json.Unmarshal(main, &s) != nil || s == "" {
			return Package{}, false, ErrInput
		}
		p.HasMain = true
	}
	if scripts := fields["scripts"]; scripts != nil {
		var keys map[string]json.RawMessage
		if json.Unmarshal(scripts, &keys) != nil || keys == nil {
			return Package{}, false, ErrInput
		}
		if start := keys["start"]; start != nil {
			var s string
			if json.Unmarshal(start, &s) != nil || s == "" {
				return Package{}, false, ErrInput
			}
			p.HasStart = true
		}
	}
	seen := make(map[string]bool)
	for _, field := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		if fields[field] == nil {
			continue
		}
		var deps map[string]json.RawMessage
		if json.Unmarshal(fields[field], &deps) != nil || deps == nil || len(deps) > maxDeps {
			return Package{}, false, ErrInput
		}
		for dep, value := range deps {
			if !packageName(dep) || len(value) < 2 || value[0] != '"' {
				return Package{}, false, ErrInput
			}
			if seen[dep] {
				continue
			}
			if len(seen) >= maxDeps {
				return Package{}, false, ErrInput
			}
			seen[dep] = true
			p.Dependencies = append(p.Dependencies, dep)
			if field == "dependencies" || field == "devDependencies" {
				p.PrimaryDependencies = append(p.PrimaryDependencies, dep)
			}
			if field == "dependencies" {
				p.RuntimeDependencies = append(p.RuntimeDependencies, dep)
			}
		}
	}
	sort.Strings(p.Dependencies)
	sort.Strings(p.PrimaryDependencies)
	sort.Strings(p.RuntimeDependencies)
	return p, hasManager, nil
}
