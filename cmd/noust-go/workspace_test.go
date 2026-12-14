// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/workspace"
)

const workspaceCanary = "PRIVATE-NOUST-WORKSPACE-CANARY-72R"

func workspaceFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"package.json":                 `{"private":true,"name":"impact-fixture","packageManager":"pnpm@9.0.0","devDependencies":{"turbo":"2.0.0"}}`,
		"pnpm-workspace.yaml":          "packages:\n  - 'apps/*'\n  - 'packages/*'\n",
		"pnpm-lock.yaml":               workspaceCanary,
		".npmrc":                       workspaceCanary,
		"turbo.json":                   workspaceCanary,
		"apps/api/package.json":        `{"name":"@test/api","scripts":{"start":"` + workspaceCanary + `"}}`,
		"apps/web/package.json":        `{"name":"@test/web","dependencies":{"next":"15.0.0","@test/ui":"workspace:*"}}`,
		"packages/ui/package.json":     `{"name":"@test/ui","dependencies":{"@test/config":"workspace:*"}}`,
		"packages/config/package.json": `{"name":"@test/config"}`,
	}
	for file, data := range files {
		destination := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func callWorkspace(t *testing.T, ctx context.Context, code int, args ...string) []byte {
	t.Helper()
	var out, stderr bytes.Buffer
	if got := run(ctx, args, &out, &stderr); got != code ||
		(code == 0) != (out.Len() > 0) || (code != 0) != (stderr.Len() > 0) {
		t.Fatalf("exit=%d want=%d, stdout=%d stderr=%d", got, code, out.Len(), stderr.Len())
	}
	if strings.Contains(out.String()+stderr.String(), workspaceCanary) {
		t.Fatal("unexpected path, argument or descriptor content")
	}
	return out.Bytes()
}

func TestWorkspaceImpact(t *testing.T) {
	ctx := context.Background()
	root := workspaceFixture(t)
	t.Setenv("NOUST_DATA_DIR", "not/an/absolute/snapshot/"+workspaceCanary)
	t.Setenv("HOME", filepath.Join(root, workspaceCanary))
	t.Setenv("PATH", "")
	// Changed files are just names. If this is opened, it would resolve
	// outside the workspace, even though the workspace is a clean input.
	changed := "packages/config/deleted.ts"
	if err := os.Symlink("/"+workspaceCanary, filepath.Join(root, changed)); err != nil {
		t.Fatal(err)
	}
	args := []string{"workspace", "impact", root, "--changed", "apps/web/index.ts", "--changed", changed, "--changed", "apps/webby/x", "--changed", "apps/web", "--json"}
	out := callWorkspace(t, ctx, 0, args...)
	if strings.Contains(string(out), root) ||
		!bytes.Equal(out, callWorkspace(t, ctx, 0, args...)) {
		t.Fatal("absolute path leaked or output is unstable")
	}
	type result struct {
		Name         string
		Directory    string
		AppType      *string `json:"app_type"`
		Deployable   bool
		DependsOn    []string `json:"depends_on"`
		MatchedPaths []string `json:"matched_paths"`
		WatchPaths   []string `json:"watch_paths"`
		Affected     bool
	}
	type response struct {
		Scope          string
		Offline        bool
		Tool           string
		PackageManager string `json:"package_manager"`
		Workspaces     []result
	}
	var got response
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal("bad JSON")
	}
	if got.Scope != "workspace_impact_preview" || !got.Offline ||
		got.Tool != "turborepo" || got.PackageManager != "pnpm" || len(got.Workspaces) != 4 {
		t.Fatal("unexpected envelope or incomplete workspace set")
	}
	api, web, config, ui := got.Workspaces[0], got.Workspaces[1], got.Workspaces[2], got.Workspaces[3]
	if api.Name != "@test/api" || api.Directory != "apps/api" || api.Affected || !api.Deployable ||
		api.AppType == nil || *api.AppType != "nodejs" || len(api.MatchedPaths) != 0 {
		t.Fatalf("unrelated application misclassified: %+v", api)
	}
	if web.Name != "@test/web" || web.Directory != "apps/web" || !web.Affected || !web.Deployable ||
		web.AppType == nil || *web.AppType != "nextjs" ||
		!reflect.DeepEqual(web.DependsOn, []string{"@test/ui"}) ||
		!reflect.DeepEqual(web.MatchedPaths, []string{"apps/web/index.ts", changed}) {
		t.Fatalf("missing direct/transitive application impact: %+v", web)
	}
	for _, lib := range []result{config, ui} {
		if lib.AppType != nil || lib.Affected || lib.Deployable || len(lib.WatchPaths) != 0 || len(lib.MatchedPaths) != 0 {
			t.Fatal("reported a library as an application")
		}
	}
	// Deleted source labels and absent root files cannot trigger filesystem
	// reads. A known root marker broadcasts impact, regardless of who imports whom.
	lock := callWorkspace(t, ctx, 0, "workspace", "impact", root, "--changed", "pnpm-lock.yaml", "--json")
	var lockGot response
	if json.Unmarshal(lock, &lockGot) != nil || len(lockGot.Workspaces) != 4 ||
		!lockGot.Workspaces[0].Affected || !lockGot.Workspaces[1].Affected ||
		lockGot.Workspaces[2].Affected || lockGot.Workspaces[3].Affected {
		t.Fatal("wrong root marker impact")
	}
	known := map[string]any{}
	if json.Unmarshal(out, &known) != nil || len(known) != 5 {
		t.Fatal("unexpected report fields")
	}
	first := known["workspaces"].([]any)[0].(map[string]any)
	for _, name := range []string{"build", "start", "scripts", "errors", "root", "problem", "raw"} {
		if _, ok := first[name]; ok {
			t.Fatal("non-metadata field leaked")
		}
	}
	for _, file := range []string{"pnpm-lock.yaml", ".npmrc", "turbo.json"} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil || string(b) != workspaceCanary {
			t.Fatal("marker was modified")
		}
	}
}

func TestWorkspaceImpactRefusals(t *testing.T) {
	ctx := context.Background()
	root := workspaceFixture(t)
	valid := []string{"workspace", "impact", root, "--changed", "apps/api", "--json"}
	for _, args := range [][]string{
		{"--help"}, {"workspace", "--help"}, {"workspace", "impact", "-h"},
	} {
		if !bytes.Contains(callWorkspace(t, ctx, 0, args...), []byte("workspace impact ROOT --changed REL")) {
			t.Fatal("missing help")
		}
	}
	for _, args := range [][]string{
		{"workspace"}, {"workspace", "create", workspaceCanary}, {"workspace", "detect", workspaceCanary},
		{"workspace", "impact", root, "--changed", "apps/api"}, {"workspace", "impact", root, "--json"},
		{"workspace", "impact", root, "--changed", "--json"}, {"workspace", "impact", root, "--changed", "--json", "--json"},
		{"--json", "workspace", "impact", root, "--changed", "apps/api"},
		append(append([]string(nil), valid...), "--json"), append(append([]string(nil), valid...), "--apply"),
		append(append([]string(nil), valid...), "--changed", "apps/api"),
	} {
		callWorkspace(t, ctx, 2, args...)
	}
	for _, root := range []string{".", "/", "https://opaque.test/repo", root + "/", root + "/../" + workspaceCanary, root + "//", ""} {
		callWorkspace(t, ctx, 2, "workspace", "impact", root, "--changed", "apps/api", "--json")
	}
	for _, path := range []string{"", ".", "../" + workspaceCanary, "/outside", "a/../../b", "a//b", "a\\b", "a/*", "a/\x1b", "\xff"} {
		callWorkspace(t, ctx, 2, "workspace", "impact", root, "--changed", path, "--json")
	}
	tooMany := []string{"workspace", "impact", root, "--json"}
	for i := 0; i <= 100; i++ {
		tooMany = append(tooMany, "--changed", fmt.Sprintf("example/%d.ts", i))
	}
	callWorkspace(t, ctx, 2, tooMany...)

	link := filepath.Join(t.TempDir(), workspaceCanary)
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{link, filepath.Join(root, workspaceCanary)} {
		callWorkspace(t, ctx, 1, "workspace", "impact", root, "--changed", "apps/api", "--json")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	callWorkspace(t, stopped, 1, valid...)
	var stderr bytes.Buffer
	if code := run(ctx, valid, workspaceShortWriter{}, &stderr); code != 1 || stderr.Len() == 0 {
		t.Fatal("short write reported success")
	}
	if err := os.WriteFile(filepath.Join(root, "apps/web/package.json"), []byte(workspaceCanary), 0600); err != nil {
		t.Fatal(err)
	}
	callWorkspace(t, ctx, 1, valid...)
}

type workspaceShortWriter struct{}

func (workspaceShortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

// Materialize the Python oracle's inert metadata as package descriptors, so
// the reader and CLI must agree with the graph in addition to exercising it
// directly. No Python, installed package, source app or script is needed.
func TestWorkspaceImpactReference(t *testing.T) {
	raw, err := os.ReadFile("../../internal/workspace/testdata/impact.json")
	var cases []struct {
		Name    string
		Input   workspace.Input
		Changed []string
		Report  map[string]any
	}
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) < 12 {
		t.Fatal("missing pinned workspace reference")
	}
	for _, v := range cases {
		t.Run(v.Name, func(t *testing.T) {
			root := t.TempDir()
			create := func(relative string, data []byte) {
				t.Helper()
				p := filepath.Join(root, relative)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeJSON := func(relative string, data any) {
				t.Helper()
				raw, err := json.Marshal(data)
				if err != nil {
					t.Fatal(err)
				}
				create(relative, raw)
			}
			rootManifest := map[string]any{"name": "fixture", "packageManager": "pnpm@9.0.0"}
			if v.Input.Tool == "turborepo" {
				rootManifest["devDependencies"] = map[string]string{"turbo": "2.0.0"}
			}
			writeJSON("package.json", rootManifest)
			var rules strings.Builder
			rules.WriteString("packages:\n")
			for _, pkg := range v.Input.Packages {
				fmt.Fprintf(&rules, "  - %q\n", pkg.Directory)
				m := map[string]any{"name": pkg.Name}
				primary := map[string]bool{}
				for _, dep := range pkg.PrimaryDependencies {
					primary[dep] = true
				}
				runtime, development, peer := map[string]string{}, map[string]string{}, map[string]string{}
				for _, dep := range pkg.RuntimeDependencies {
					runtime[dep] = "1.0.0"
				}
				for _, dep := range pkg.Dependencies {
					if runtime[dep] != "" {
						continue
					}
					if primary[dep] {
						development[dep] = "1.0.0"
					} else {
						peer[dep] = "1.0.0"
					}
				}
				m["dependencies"], m["devDependencies"], m["peerDependencies"] = runtime, development, peer
				if pkg.HasMain {
					m["main"] = "index.js"
				}
				if pkg.HasStart {
					m["scripts"] = map[string]string{"start": workspaceCanary}
				}
				writeJSON(pkg.Directory+"/package.json", m)
				if pkg.HasNextConfig {
					create(pkg.Directory+"/next.config.js", []byte(workspaceCanary))
				}
			}
			create("pnpm-workspace.yaml", []byte(rules.String()))
			for _, file := range v.Input.RootFiles {
				switch file {
				case ".npmrc", "pnpm-lock.yaml", "turbo.json":
					create(file, []byte(workspaceCanary))
				}
			}
			args := []string{"workspace", "impact", root, "--json"}
			for _, changed := range v.Changed {
				args = append(args, "--changed", changed)
			}
			out := callWorkspace(t, context.Background(), 0, args...)
			var report map[string]any
			v.Report["scope"], v.Report["offline"] = "workspace_impact_preview", true
			if json.Unmarshal(out, &report) != nil || !reflect.DeepEqual(report, v.Report) {
				t.Fatal("full workspace report differs from the pinned reference")
			}
		})
	}
}
