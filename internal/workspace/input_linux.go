// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// The frozen syscall package doesn't define O_PATH on Linux/amd64. A
// metadata descriptor pins the object without opening devices or FIFOs for
// reading. Combined with O_NOFOLLOW a link is itself inspected, then refused.
const openPath = 0x200000

type inventory struct {
	ctx              context.Context
	remainingBytes   int
	remainingEntries int
}

func readInput(ctx context.Context, root string) (Input, error) {
	base, err := os.Open("/")
	if err != nil {
		return Input{}, ErrInput
	}
	defer base.Close()
	tree := inventory{ctx: ctx, remainingBytes: inputTotalBytes, remainingEntries: inputMaxEntries}
	dir, err := tree.descend(base, root[1:], false)
	if err != nil || dir == nil {
		return Input{}, ErrInput
	}
	defer dir.Close()

	in := Input{Tool: "pnpm", PackageManager: "pnpm"}
	raw, ok, err := tree.file(dir, "package.json", true)
	if err != nil || !ok {
		return Input{}, ErrInput
	}
	_, manager, err := manifest(raw, "")
	if err != nil {
		return Input{}, err
	}
	raw, ok, err = tree.file(dir, "pnpm-workspace.yaml", true)
	if err != nil || !ok {
		return Input{}, ErrInput
	}
	rules, err := selections(raw)
	if err != nil {
		return Input{}, err
	}
	for _, name := range []string{"yarn.lock", "package-lock.json", "npm-shrinkwrap.json", "bun.lock", "bun.lockb", "lerna.json", "nx.json"} {
		if _, present, err := tree.file(dir, name, false); err != nil || present {
			return Input{}, ErrInput
		}
	}
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "turbo.json", ".npmrc"} {
		_, present, err := tree.file(dir, name, false)
		if err != nil || (!present && (name == "package.json" || name == "pnpm-workspace.yaml")) {
			return Input{}, ErrInput
		}
		if present {
			in.RootFiles = append(in.RootFiles, name)
			switch name {
			case "pnpm-lock.yaml":
				manager = true
			case "turbo.json":
				in.Tool = "turborepo"
			}
		}
	}
	if !manager {
		return Input{}, ErrInput
	}
	// Expand each positive prefix once, independent of the number or order
	// of later exclusions. Never walk the entire repository.
	prefixes := map[string]bool{}
	for _, rule := range rules {
		if !rule.exclude {
			prefixes[rule.prefix] = prefixes[rule.prefix] || rule.name == "*"
		}
	}
	for prefix, glob := range prefixes {
		if err := tree.collect(dir, prefix, glob, rules, &in); err != nil {
			return Input{}, err
		}
	}
	sort.Slice(in.Packages, func(i, j int) bool {
		a, b := in.Packages[i].Directory, in.Packages[j].Directory
		return depth(a) < depth(b) || depth(a) == depth(b) && a < b
	})
	return in, nil
}

// lookup accepts exactly one component. A missing entry is (nil, nil);
// every other lookup failure aborts the entire preview. Once inside the
// nominated root, also reject filesystem changes across device boundaries.
func (t *inventory) lookup(parent *os.File, name string, inside bool) (*os.File, error) {
	if t.ctx.Err() != nil || name == "" || name == "." || name == ".." || vcs(name) ||
		strings.ContainsAny(name, "/\x00") {
		return nil, ErrInput
	}
	fd, err := syscall.Openat(int(parent.Fd()), name, openPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	runtime.KeepAlive(parent)
	if errors.Is(err, syscall.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrInput
	}
	f := os.NewFile(uintptr(fd), name)
	info, err := f.Stat()
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		f.Close()
		return nil, ErrInput
	}
	if inside {
		dir, err := parent.Stat()
		if err != nil || dir.Sys().(*syscall.Stat_t).Dev != info.Sys().(*syscall.Stat_t).Dev {
			f.Close()
			return nil, ErrInput
		}
	}
	return f, nil
}

// Descend one component at a time. Never resolve a partially checked path
// against the process working directory or reopen a parent by its name.
func (t *inventory) descend(base *os.File, relative string, inside bool) (*os.File, error) {
	dir := base
	for _, part := range strings.Split(relative, "/") {
		child, err := t.lookup(dir, part, inside)
		if dir != base {
			dir.Close()
		}
		if err != nil || child == nil {
			return nil, err
		}
		if info, err := child.Stat(); err != nil || !info.IsDir() {
			child.Close()
			return nil, ErrInput
		}
		dir = child
	}
	return dir, nil
}

// file returns the bytes only for the two named manifests. The procfs alias
// refers to our already-held regular file, never a user-controlled pathname.
// A lockfile, .npmrc or Next config is checked for presence, never read.
func (t *inventory) file(dir *os.File, name string, read bool) ([]byte, bool, error) {
	ref, err := t.lookup(dir, name, true)
	if err != nil || ref == nil {
		return nil, false, err
	}
	defer ref.Close()
	before, err := ref.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, false, ErrInput
	}
	if !read {
		return nil, true, nil
	}
	if (name != "package.json" && name != "pnpm-workspace.yaml") ||
		before.Size() <= 0 || before.Size() > inputMaxFile || before.Size() > int64(t.remainingBytes) {
		return nil, false, ErrInput
	}
	f, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(int(ref.Fd())), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, ErrInput
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !os.SameFile(before, info) {
		return nil, false, ErrInput
	}
	buf, err := io.ReadAll(io.LimitReader(f, before.Size()+1))
	if err != nil || int64(len(buf)) != before.Size() {
		return nil, false, ErrInput
	}
	after, err := f.Stat()
	if err != nil || before.Sys().(*syscall.Stat_t).Ctim != after.Sys().(*syscall.Stat_t).Ctim {
		return nil, false, ErrInput
	}
	t.remainingBytes -= len(buf)
	return buf, true, nil
}

func (t *inventory) names(dir *os.File) ([]string, error) {
	fd, err := syscall.Openat(int(dir.Fd()), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	runtime.KeepAlive(dir)
	if err != nil {
		return nil, ErrInput
	}
	f := os.NewFile(uintptr(fd), ".")
	defer f.Close()
	list, err := f.Readdirnames(t.remainingEntries + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(list) > t.remainingEntries {
		return nil, ErrInput
	}
	t.remainingEntries -= len(list)
	return list, nil
}

func (t *inventory) collect(root *os.File, prefix string, glob bool, rules []selection, in *Input) error {
	dir := root
	if prefix != "" {
		child, err := t.descend(root, prefix, true)
		if err != nil || child == nil {
			return err
		}
		defer child.Close()
		dir = child
	}
	var names []string
	if glob {
		entries, err := t.names(dir)
		if err != nil {
			return err
		}
		names = entries
	} else {
		listed := map[string]bool{}
		for _, r := range rules {
			if r.prefix == prefix && !r.exclude && !listed[r.name] {
				names = append(names, r.name)
				listed[r.name] = true
			}
		}
	}
	for _, name := range names {
		if t.ctx.Err() != nil {
			return ErrInput
		}
		switch name {
		case "node_modules", ".turbo", ".next", "dist", "build", ".yarn":
			continue
		}
		if vcs(name) {
			continue
		}
		// The last matching declaration wins. An excluded directory is
		// never opened just to find out whether it holds a manifest.
		selected := false
		for _, r := range rules {
			if r.prefix == prefix && (r.name == "*" || r.name == name) {
				selected = !r.exclude
			}
		}
		if selected {
			if err := t.add(dir, prefix, name, in); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *inventory) add(parent *os.File, prefix, name string, in *Input) error {
	dir, err := t.lookup(parent, name, true)
	if err != nil || dir == nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return ErrInput
	}
	if !info.IsDir() {
		return nil
	}
	rel := name
	if prefix != "" {
		rel = prefix + "/" + name
	}
	if !inputDirectory(rel) {
		return ErrInput
	}
	// Beyond the limit, check presence only: never read manifest 101.
	raw, ok, err := t.file(dir, "package.json", len(in.Packages) < MaxPackages)
	if err != nil || !ok {
		return err
	}
	if len(in.Packages) >= MaxPackages {
		return ErrInput
	}
	p, _, err := manifest(raw, rel)
	if err != nil {
		return err
	}
	for _, other := range in.Packages {
		if other.Name == p.Name {
			return ErrInput
		}
	}
	files, err := t.names(dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		switch file {
		case "next.config.js", "next.config.mjs", "next.config.ts":
			if _, exists, err := t.file(dir, file, false); err != nil || !exists {
				return ErrInput
			}
			p.HasNextConfig = true
		// Reject conflicting package-level detectors, rather than silently
		// classifying a mixed-runtime application as a plain Node project.
		case "angular.json", "composer.json", "index.php", "Dockerfile", "Containerfile",
			"docker-compose.prod.yaml", "docker-compose.prod.yml", "docker-compose.yml",
			"docker-compose.yaml", "compose.yml", "compose.yaml", "pnpm-workspace.yaml",
			"lerna.json", "nx.json", "turbo.json", "requirements.txt", "pyproject.toml", "Pipfile",
			"setup.py", "go.mod", "Cargo.toml", "Gemfile", "mix.exs", "deno.json", "deno.jsonc",
			"pom.xml", "build.gradle", "build.gradle.kts", "global.json":
			return ErrInput
		default:
			for _, prefix := range []string{"vite.config.", "react-router.config.", "svelte.config.", "nuxt.config.", "astro.config.", "next.config."} {
				if strings.HasPrefix(file, prefix) {
					return ErrInput
				}
			}
			for _, suffix := range []string{".csproj", ".fsproj", ".vbproj", ".sln", ".slnx"} {
				if strings.HasSuffix(file, suffix) {
					return ErrInput
				}
			}
		}
	}
	in.Packages = append(in.Packages, p)
	return nil
}
