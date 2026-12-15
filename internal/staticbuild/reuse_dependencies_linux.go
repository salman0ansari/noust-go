// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	currentRuntimeStamp = ".noust-runtime.json"
	legacyRuntimeStamp  = ".wasm-runtime.json"
	maxLockBytes        = 256 << 10
	maxStampBytes       = 16 << 10
	maxFactBytes        = 2 << 10
	maxPackageBytes     = 64 << 10
)

var lockfiles = [...]string{
	"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lockb", "bun.lock",
	"requirements.txt", "poetry.lock", "uv.lock", "Pipfile.lock",
}
var dependencyDirs = [...]string{"node_modules", ".venv", "venv"}
var safeShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// installStampCommand matches Python shlex.join, which is intentionally
// narrower than the build block's human-facing commandText formatter.
func installStampCommand(argv []string) string {
	out := make([]string, len(argv))
	for i, word := range argv {
		if safeShellWord.MatchString(word) {
			out[i] = word
		} else {
			out[i] = "'" + strings.ReplaceAll(word, "'", "'\"'\"'") + "'"
		}
	}
	return strings.Join(out, " ")
}

type inputPin struct {
	Name   string
	SHA256 string
}

type stampPin struct {
	Directory string
	File      inputPin
}

type dependencyEvidence struct {
	Locks          []inputPin
	Stamps         []stampPin
	PackageManager string
	PackageJSON    string
	RuntimeFacts   string
}

func (e dependencyEvidence) sha() string {
	raw, _ := json.Marshal(e)
	return digest(append([]byte("noust/synthetic-dependency-evidence/v1\x00"), raw...))
}

func cleanReason(cfg Config, noCache bool) string {
	if noCache {
		return "no_cache_requested"
	}
	if cfg.Cache != nil && !*cfg.Cache {
		return "build_cache_disabled"
	}
	return ""
}

func lockPins(ctx context.Context, active, candidate *os.File) ([]inputPin, string) {
	pins := make([]inputPin, 0, len(lockfiles)+1)
	// Python detects npm-shrinkwrap as an npm project, but omits it from
	// lockfiles_match. Don't reuse a fixture if that extra input drifted;
	// it still cannot make a shrinkwrap-only project reuse-eligible.
	for _, name := range append(lockfiles[:len(lockfiles):len(lockfiles)], "npm-shrinkwrap.json") {
		if ctx.Err() != nil {
			return nil, "interrupted"
		}
		prev, pErr := readBound(active, name, maxLockBytes, false)
		next, nErr := readBound(candidate, name, maxLockBytes, false)
		absent := func(err error) bool { return errors.Is(err, os.ErrNotExist) }
		if pErr != nil && !absent(pErr) || nErr != nil && !absent(nErr) {
			return nil, "unsafe_lock_metadata"
		}
		if absent(pErr) != absent(nErr) || !bytes.Equal(prev, next) {
			return nil, "lockfiles_changed"
		}
		if pErr == nil {
			pins = append(pins, inputPin{Name: name, SHA256: digest(prev)})
		}
	}
	if len(pins) == 0 || len(pins) == 1 && pins[0].Name == "npm-shrinkwrap.json" {
		return nil, "no_lockfile"
	}
	return pins, ""
}

func packageManager(candidate *os.File, locks []inputPin) (string, string, error) {
	for _, a := range [][2]string{
		{"pnpm-lock.yaml", "pnpm"}, {"bun.lockb", "bun"}, {"bun.lock", "bun"},
		{"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"npm-shrinkwrap.json", "npm"},
	} {
		for _, lock := range locks {
			if lock.Name == a[0] {
				return a[1], "", nil
			}
		}
	}
	raw, err := readBound(candidate, "package.json", maxPackageBytes, false)
	if errors.Is(err, os.ErrNotExist) {
		return "npm", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var fields map[string]json.RawMessage
	var declaration string
	if utf8.Valid(raw) && json.Unmarshal(raw, &fields) == nil &&
		json.Unmarshal(fields["packageManager"], &declaration) == nil {
		name, _, _ := strings.Cut(declaration, "@")
		switch name {
		case "pnpm", "bun", "yarn", "npm":
			return name, digest(raw), nil
		}
	}
	return "npm", digest(raw), nil
}

// flatStrings rejects duplicate keys, alternative structures, null and
// invalid encoding. Bounds on the input and each field are defense in depth;
// none of these bytes is executed or included raw in a result.
func flatStrings(raw []byte) (map[string]string, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	kv := map[string]string{}
	for dec.More() {
		key, kErr := dec.Token()
		value, vErr := dec.Token()
		k, ks := key.(string)
		v, vs := value.(string)
		if kErr != nil || vErr != nil || !ks || !vs || len(k) > 64 || len(v) > 4096 || len(kv) == 16 {
			return nil, false
		}
		if _, duplicate := kv[k]; duplicate {
			return nil, false
		}
		kv[k] = v
	}
	if t, err := dec.Token(); t != json.Delim('}') || err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return kv, true
}

func readRuntimeFacts(root *os.File) (map[string]string, string, string) {
	raw, err := readBound(root, "runtime.json", maxFactBytes, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", "missing_runtime_facts"
	}
	if err != nil {
		return nil, "", "invalid_runtime_facts"
	}
	facts, ok := flatStrings(raw)
	if !ok || len(facts) > 6 {
		return nil, "", "invalid_runtime_facts"
	}
	for name, output := range facts {
		switch name {
		case "node", "npm", "pnpm", "yarn", "bun", "python3":
		default:
			return nil, "", "invalid_runtime_facts"
		}
		if len(output) == 0 || len(output) > 128 || strings.ContainsAny(output, "\x00\r\n") {
			return nil, "", "invalid_runtime_facts"
		}
	}
	return facts, digest(raw), ""
}

func runtimeKey(which, manager, install string, facts map[string]string) map[string]string {
	tools := []string{"python3"}
	if which == "node_modules" {
		tools = []string{"node", manager}
	}
	key := make(map[string]string, len(tools)+1)
	for _, tool := range tools {
		if facts[tool] == "" {
			return nil
		}
		key[tool] = facts[tool]
	}
	if install != "" {
		key["install"] = install
	}
	return key
}

func stamp(dir *os.File) (map[string]string, inputPin) {
	for _, name := range []string{currentRuntimeStamp, legacyRuntimeStamp} {
		st, err := os.Lstat(child(dir, name))
		if errors.Is(err, os.ErrNotExist) || err == nil && st.Mode()&os.ModeSymlink != 0 {
			continue // A link never participates, including when modern wins.
		}
		if err == nil {
			raw, err := readBound(dir, name, maxStampBytes, false)
			if err == nil {
				key, ok := flatStrings(raw)
				if ok {
					return key, inputPin{Name: name, SHA256: digest(raw)}
				}
			}
		}
		break // A present, invalid modern stamp does not fall back.
	}
	return nil, inputPin{}
}

func planDependencies(ctx context.Context, root, candidate *os.File, cfg Config, noCache bool) (dependencyEvidence, string) {
	e := dependencyEvidence{}
	if clean := cleanReason(cfg, noCache); clean != "" {
		return e, clean // no old tree, stamp, or runtime is even read
	}
	active, err := leaf(root, "active", true, true)
	if errors.Is(err, os.ErrNotExist) {
		return e, "no_active_sample"
	}
	if err != nil {
		return e, "unsafe_active_sample"
	}
	defer active.Close()
	if !unmanaged(active) {
		return e, "unsafe_active_sample"
	}
	oldBase, err := reuseProject(active, cfg.Base)
	if errors.Is(err, os.ErrNotExist) {
		return e, "no_lockfile"
	}
	if err != nil {
		return e, "unsafe_active_sample"
	}
	defer oldBase.Close()
	locks, reason := lockPins(ctx, oldBase, candidate)
	if reason != "" {
		return e, reason
	}
	e.Locks = locks
	var facts map[string]string
	for _, dir := range dependencyDirs {
		if ctx.Err() != nil {
			return dependencyEvidence{}, "interrupted"
		}
		info, err := os.Lstat(child(oldBase, dir))
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
			continue // includes symlink and ordinary non-directory
		}
		if err != nil {
			return dependencyEvidence{}, "unsafe_dependency_directory"
		}
		if _, err := os.Lstat(child(candidate, dir)); err == nil {
			continue // lexists, including a dangling symlink
		} else if !errors.Is(err, os.ErrNotExist) {
			return dependencyEvidence{}, "unsafe_dependency_directory"
		}
		src, err := leaf(oldBase, dir, true, false)
		if err != nil {
			return dependencyEvidence{}, "unsafe_dependency_directory"
		}
		got, pin := stamp(src)
		src.Close()
		if facts == nil {
			facts, e.RuntimeFacts, reason = readRuntimeFacts(root)
			if reason != "" {
				return dependencyEvidence{}, reason
			}
		}
		if dir == "node_modules" {
			e.PackageManager, e.PackageJSON, err = packageManager(candidate, locks)
			if err != nil {
				return dependencyEvidence{}, "unsafe_package_metadata"
			}
		}
		want := runtimeKey(dir, e.PackageManager, installStampCommand(cfg.Install), facts)
		if want == nil {
			return dependencyEvidence{}, "runtime_version_unavailable"
		}
		if got == nil {
			return dependencyEvidence{}, "runtime_stamp_unavailable"
		}
		if !maps.Equal(got, want) {
			return dependencyEvidence{}, "runtime_stamp_changed"
		}
		e.Stamps = append(e.Stamps, stampPin{Directory: dir, File: pin})
	}
	if len(e.Stamps) == 0 {
		return dependencyEvidence{}, "no_reusable_dependency_directory"
	}
	return e, ""
}
