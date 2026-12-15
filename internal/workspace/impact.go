// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"sort"
	"strings"
)

// PyNoust's ROOT_FILES order is observable in each app's watch list.
var rootOrder = [...]string{
	"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "yarn.lock",
	"package-lock.json", "bun.lockb", "bun.lock", "turbo.json", "nx.json",
	"lerna.json", ".npmrc",
}

// Impact combines the bounded JS workspace graph with a supplied list of
// changed paths. On any incomplete or unsupported input it returns no report.
func Impact(ctx context.Context, in Input, changed []string) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if err := ValidateChanges(changed); err != nil {
		return Report{}, err
	}
	roots, ok := rootWatch(in)
	if !ok || len(in.Packages) > MaxPackages {
		return Report{}, ErrGraph
	}
	packages := append([]Package(nil), in.Packages...)
	sort.Slice(packages, func(i, j int) bool {
		a, b := packages[i].Directory, packages[j].Directory
		return depth(a) < depth(b) || depth(a) == depth(b) && a < b
	})

	index := make(map[string]Package, len(packages))
	dirs := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		if !packageName(pkg.Name) || !packageDir(pkg.Directory) || dirs[pkg.Directory] {
			return Report{}, ErrGraph
		}
		if _, duplicated := index[pkg.Name]; duplicated {
			return Report{}, ErrGraph
		}
		index[pkg.Name], dirs[pkg.Directory] = pkg, true
	}

	direct := make(map[string][]string, len(packages))
	results := make([]Result, 0, len(packages))
	for _, pkg := range packages {
		all, primary, runtime, ok := depSets(pkg)
		if !ok {
			return Report{}, ErrGraph
		}
		kind, reason, ok := classify(pkg, all, primary, runtime)
		if !ok {
			return Report{}, ErrGraph
		}
		r := Result{
			Name: pkg.Name, Directory: pkg.Directory, Reason: reason,
			DependsOn: []string{}, WatchPaths: []string{}, MatchedPaths: []string{},
		}
		if kind != "" {
			r.AppType, r.Deployable = &kind, true
		}
		for name := range all {
			if _, local := index[name]; local && name != pkg.Name {
				r.DependsOn = append(r.DependsOn, name)
			}
		}
		sort.Strings(r.DependsOn)
		direct[pkg.Name] = r.DependsOn
		results = append(results, r)
	}

	for i := range results {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		r := &results[i]
		if !r.Deployable {
			continue
		}
		r.WatchPaths = append(r.WatchPaths, r.Directory+"/**")
		for _, dep := range closure(r.Name, direct) {
			r.WatchPaths = append(r.WatchPaths, index[dep].Directory+"/**")
		}
		r.WatchPaths = append(r.WatchPaths, roots...)
		if len(r.WatchPaths) > 100 {
			return Report{}, ErrGraph // upstream's limit for a configured app
		}
		for _, path := range changed {
			for _, watch := range r.WatchPaths {
				if watchMatches(watch, path) {
					r.MatchedPaths = append(r.MatchedPaths, path)
					break
				}
			}
		}
		r.Affected = len(r.MatchedPaths) > 0
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	return Report{Tool: in.Tool, PackageManager: in.PackageManager, Workspaces: results}, nil
}

func depth(path string) int { return strings.Count(path, "/") }

func rootWatch(in Input) ([]string, bool) {
	if (in.Tool != "pnpm" && in.Tool != "turborepo") || in.PackageManager != "pnpm" ||
		len(in.RootFiles) > len(rootOrder) {
		return nil, false
	}
	seen := make(map[string]bool, len(in.RootFiles))
	for _, name := range in.RootFiles {
		if seen[name] {
			return nil, false
		}
		seen[name] = true
	}
	if !seen["pnpm-workspace.yaml"] || (in.Tool == "turborepo") != seen["turbo.json"] ||
		seen["nx.json"] || seen["lerna.json"] {
		return nil, false
	}
	ordered := make([]string, 0, len(seen))
	for _, name := range rootOrder {
		if seen[name] {
			ordered = append(ordered, name)
		}
	}
	return ordered, len(ordered) == len(seen)
}

func dependencySet(names []string) (map[string]bool, bool) {
	if len(names) > maxDeps {
		return nil, false
	}
	found := make(map[string]bool, len(names))
	for _, name := range names {
		if !packageName(name) || found[name] {
			return nil, false
		}
		found[name] = true
	}
	return found, true
}

func depSets(pkg Package) (all, primary, runtime map[string]bool, ok bool) {
	all, ok = dependencySet(pkg.Dependencies)
	if !ok {
		return nil, nil, nil, false
	}
	primary, ok = dependencySet(pkg.PrimaryDependencies)
	if !ok {
		return nil, nil, nil, false
	}
	runtime, ok = dependencySet(pkg.RuntimeDependencies)
	if !ok {
		return nil, nil, nil, false
	}
	for name := range primary {
		if !all[name] {
			return nil, nil, nil, false
		}
	}
	for name := range runtime {
		if !primary[name] {
			return nil, nil, nil, false
		}
	}
	return all, primary, runtime, true
}

func classify(pkg Package, all, primary, runtime map[string]bool) (kind, reason string, ok bool) {
	// Other JS framework markers in any dependency field are explicitly outside
	// this profile, even if Next or generic Node markers are also present.
	for dep := range all {
		switch dep {
		case "vite", "@angular/core", "@sveltejs/kit", "astro", "nuxt", "nuxt3",
			"nuxt-edge", "nuxt-nightly", "@remix-run/react", "@remix-run/node",
			"@remix-run/serve", "@remix-run/dev", "@remix-run/express", "@react-router/dev",
			"@react-router/node", "@react-router/serve":
			return "", "", false
		}
	}
	if primary["next"] || pkg.HasNextConfig {
		return "nextjs", "", true
	}
	if all["next"] {
		return "", "", false
	}
	// First the pinned Node detector, then the workspace classifier, which
	// excludes a package with only a main module and no server indicators.
	if !(pkg.HasMain || pkg.HasStart || runtime["express"] || runtime["fastify"] || runtime["koa"]) {
		return "", "Noust has no type that deploys it", true
	}
	if pkg.HasStart || all["express"] || all["fastify"] || all["koa"] || all["hono"] ||
		all["@nestjs/core"] || all["@hapi/hapi"] || all["restify"] || all["polka"] {
		return "nodejs", "", true
	}
	return "", "a library: it has no start script and no server framework", true
}

func closure(name string, direct map[string][]string) []string {
	seen := map[string]bool{name: true}
	// Each name is queued at most once, including in cyclic graphs.
	pending := []string{name}
	result := []string{}
	for len(pending) > 0 {
		key := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, dep := range direct[key] {
			if !seen[dep] {
				seen[dep] = true
				pending = append(pending, dep)
				result = append(result, dep)
			}
		}
	}
	sort.Strings(result)
	return result
}
