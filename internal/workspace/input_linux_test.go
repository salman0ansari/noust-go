// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func putInput(t *testing.T, root, path, content string) {
	t.Helper()
	dest := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func tinyInput(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	putInput(t, root, "package.json", `{"private":true,"packageManager":"pnpm@9.1.0+sha512.123"}`)
	putInput(t, root, "pnpm-workspace.yaml", "packages:\n  - apps/*\n")
	putInput(t, root, "apps/a/package.json", `{"name":"a","scripts":{"start":"unused"}}`)
	return root
}

func readOK(t *testing.T, root string) Input {
	t.Helper()
	in, err := Read(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func refuseInput(t *testing.T, root string) {
	t.Helper()
	in, err := Read(context.Background(), root)
	if err != ErrInput || !reflect.DeepEqual(in, Input{}) {
		t.Fatalf("expected a fixed error and no inventory, got %v, %d packages", err, len(in.Packages))
	}
}

func TestReadTurbo(t *testing.T) {
	// tests/support/workspaces.py:turbo, with inert values substituted for
	// versions, scripts and marker contents that should never be returned.
	root := t.TempDir()
	for file, content := range map[string]string{
		"package.json":                 `{"name":"acme","private":true,"devDependencies":{"turbo":"2"}}`,
		"pnpm-workspace.yaml":          "packages:\n  - apps/*\n  - packages/*\n",
		"pnpm-lock.yaml":               "unused",
		"turbo.json":                   "unused",
		"apps/api/package.json":        `{"name":"@acme/api","scripts":{"start":"unused"},"dependencies":{"express":"4","@acme/ui":"workspace:*","@acme/db":"workspace:*"}}`,
		"apps/web/package.json":        `{"name":"web","dependencies":{"next":"15","react":"19","@acme/ui":"workspace:*"}}`,
		"packages/ui/package.json":     `{"name":"@acme/ui","main":"index.js","dependencies":{"react":"19"}}`,
		"packages/db/package.json":     `{"name":"@acme/db","main":"index.js","dependencies":{"@acme/config":"workspace:*"}}`,
		"packages/config/package.json": `{"name":"@acme/config","main":"index.js"}`,
	} {
		putInput(t, root, file, content)
	}
	in := readOK(t, root)
	if in.PackageManager != "pnpm" || in.Tool != "turborepo" ||
		!slices.Equal(in.RootFiles, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "turbo.json"}) ||
		len(in.Packages) != 5 || !in.Packages[0].HasStart || in.Packages[1].HasMain ||
		!in.Packages[2].HasMain || strings.Contains(fmt.Sprint(in), "unused") {
		t.Fatalf("unexpected projection: %#v", in)
	}
	report, err := Impact(context.Background(), in, []string{"packages/config/index.js"})
	if err != nil || len(report.Workspaces) != 5 {
		t.Fatalf("unexpected impact: %v", err)
	}
	for _, w := range report.Workspaces {
		if w.Affected != (w.Name == "@acme/api") {
			t.Errorf("unexpected impact for %q", w.Name)
		}
	}
}

func TestReadDeclarations(t *testing.T) {
	root := tinyInput(t)
	putInput(t, root, "pnpm-workspace.yaml", "# local\r\npackages:\r\n  - 'apps/*'\r\n  - '!apps/b'\r\n  - \"apps/c\" # again\r\n  - tools/js/bin/cli\r\n  - worker\r\n")
	putInput(t, root, "apps/b/package.json", "excluded")
	putInput(t, root, "apps/node_modules/package.json", "ignored")
	putInput(t, root, "apps/README", "not a directory")
	putInput(t, root, "apps/docs/help.md", "not a package")
	putInput(t, root, "apps/c/package.json", `{"dependencies":{"z":"1"},"devDependencies":{"z":"2","a":"*"},"optionalDependencies":{"c":"1"},"peerDependencies":{"b":"2"}}`)
	putInput(t, root, "apps/c/next.config.mjs", "unused")
	putInput(t, root, "tools/js/bin/cli/package.json", `{"main":"unused"}`)
	putInput(t, root, "worker/package.json", `{}`)
	putInput(t, root, ".npmrc", "unused")
	in := readOK(t, root)
	if in.Tool != "pnpm" || !slices.Contains(in.RootFiles, ".npmrc") || len(in.Packages) != 4 {
		t.Fatalf("unexpected packages: %#v", in)
	}
	p := in.Packages[2]
	if in.Packages[0].Directory != "worker" || in.Packages[3].Directory != "tools/js/bin/cli" ||
		p.Name != "c" || !p.HasNextConfig || !slices.Equal(p.Dependencies, []string{"a", "b", "c", "z"}) ||
		!slices.Equal(p.PrimaryDependencies, []string{"a", "z"}) || !slices.Equal(p.RuntimeDependencies, []string{"z"}) {
		t.Fatalf("unexpected metadata: %#v", in)
	}
	putInput(t, root, "pnpm-workspace.yaml", "packages:\n- apps/*\n- '!apps/*'\n- 'apps/c'\n")
	if in := readOK(t, root); len(in.Packages) != 1 || in.Packages[0].Name != "c" {
		t.Fatal("ordered exclude and re-include")
	}
}

func TestReadRejectsDeclarations(t *testing.T) {
	root := tinyInput(t)
	for _, yaml := range []string{
		"other:\n  - apps/*", "packages: []", "packages:\n  - 'apps/*'\nother: true", "packages:\n  - apps/*\npackages:\n  - apps/a",
		"packages:\n  - apps/*\n  - !apps/a", "packages:\n  - !tag apps/*", "packages:\n  - &list apps/*\n  - *list",
		"packages:\n  - apps/*\n   - apps/a", "packages:\n  - apps/*\n---\npackages:\n  - apps/a",
		"packages:\n  - apps/*\n  - apps/*\x00", "packages:\n  - apps/*\n  - 'apps/a", "packages:\n  - apps/*\n  - \"apps/a'\n",
		"packages:\n  - apps/*\n  - apps/b\u0085", "packages:\n" + strings.Repeat("  - apps/*\n", inputMaxRules+1),
	} {
		putInput(t, root, "pnpm-workspace.yaml", yaml)
		refuseInput(t, root)
	}
	for _, pattern := range []string{
		"../other", "/tmp", "apps/../a", "apps//a", "apps/**", "apps/a?", "apps/[ab]", "*", "apps/./a", "apps/*/nested",
		"apps/./*", "apps//*", "a/b/c/d/*", "a/b/c/d/e", ".git/*", ".hg/dir", "node_modules/*", "build/abc", "a\\b", "apps/a ", "!!apps/a",
	} {
		putInput(t, root, "pnpm-workspace.yaml", "packages:\n  - apps/*\n  - '"+pattern+"'\n")
		refuseInput(t, root)
	}
	putInput(t, root, "pnpm-workspace.yaml", "packages:\n  - apps/*\n")
	for _, invalid := range []string{
		"", "null", "[]", "[]{}", "{} {}", `{"name":"a","\u006eame":"b"}`, `{"x":{"a":1,"a":2}}`,
		`{"name":"../x"}`, `{"name":false}`, `{"name":"a"}`, `{"name":null}`, `{"name":"\ud800"}`, "{\"x\":\"\xff\"}",
		`{"scripts":null}`, `{"scripts":{"start":true}}`, `{"main":{}}`, `{"dependencies":{"x":null}}`, `{"workspaces":[]}`,
		`{"dependencies":[]}`, `{"devDependencies":{"x y":"1"}}`, `{"packageManager":"npm"}`, `{"packageManager":42}`,
		`{"x":` + strings.Repeat("[", 33) + strings.Repeat("]", 33) + "}",
	} {
		putInput(t, root, "apps/b/package.json", invalid)
		refuseInput(t, root)
	}
}

func TestReadLimits(t *testing.T) {
	t.Run("packages", func(t *testing.T) {
		root := tinyInput(t)
		for i := 1; i < MaxPackages; i++ {
			putInput(t, root, fmt.Sprintf("apps/p%d/package.json", i), "{}")
		}
		if len(readOK(t, root).Packages) != MaxPackages {
			t.Fatal("wrong package count")
		}
		putInput(t, root, "apps/extra/package.json", "{}")
		refuseInput(t, root)
	})
	t.Run("dependencies", func(t *testing.T) {
		root := tinyInput(t)
		var deps []string
		for i := 0; i < maxDeps; i++ {
			deps = append(deps, fmt.Sprintf(`"dep%d":"*"`, i))
		}
		body := `{"dependencies":{` + strings.Join(deps, ",") + `}`
		putInput(t, root, "apps/a/package.json", body+"}")
		if len(readOK(t, root).Packages[0].Dependencies) != maxDeps {
			t.Fatal("wrong dependency count")
		}
		putInput(t, root, "apps/a/package.json", body+`,"peerDependencies":{"extra":"1"}}`)
		refuseInput(t, root)
	})
	t.Run("sizes", func(t *testing.T) {
		root := tinyInput(t)
		big := "{}" + strings.Repeat(" ", inputMaxFile-2)
		putInput(t, root, "apps/a/package.json", big)
		readOK(t, root)
		putInput(t, root, "apps/a/package.json", big+" ")
		refuseInput(t, root)
		putInput(t, root, "apps/a/package.json", big)
		for i := 1; i < inputTotalBytes/inputMaxFile; i++ {
			putInput(t, root, fmt.Sprintf("apps/p%d/package.json", i), big)
		}
		refuseInput(t, root)
	})
	t.Run("entry budget", func(t *testing.T) {
		root := tinyInput(t)
		f, err := os.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		tree := inventory{ctx: context.Background(), remainingEntries: 3}
		if entries, err := tree.names(f); err != nil || len(entries) != 3 {
			t.Fatal("entry boundary")
		}
		if _, err := tree.names(f); err != ErrInput {
			t.Fatal("aggregate entry budget")
		}
	})
}

func TestReadRefusesUnsafeObjects(t *testing.T) {
	root := tinyInput(t)
	for _, path := range []string{"", "/", ".", "repo", root + "/.", root + "//", root + "/../repo", root + "/.GIT", root + "/a\n", root + "\x00", "/" + strings.Repeat("a", 4095)} {
		if ValidRoot(path) {
			t.Errorf("accepted unsafe spelling %q", path)
		}
		refuseInput(t, path)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Read(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	outside := tinyInput(t)
	for _, path := range []string{"root", "ancestor", "apps", "apps/b", "apps/b/package.json", "apps/a/next.config.js", "turbo.json", ".npmrc", "pnpm-lock.yaml"} {
		t.Run(path, func(t *testing.T) {
			root := tinyInput(t)
			if path == "root" || path == "ancestor" {
				dest := t.TempDir() + "/link"
				if err := os.Symlink(outside, dest); err != nil {
					t.Fatal(err)
				}
				if path == "ancestor" {
					dest += "/apps"
				}
				refuseInput(t, dest)
				return
			}
			if path == "apps" {
				if err := os.Rename(root+"/apps", root+"/other"); err != nil {
					t.Fatal(err)
				}
			}
			write := filepath.Join(root, path)
			if err := os.MkdirAll(filepath.Dir(write), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside+"/package.json", write); err != nil {
				t.Fatal(err)
			}
			refuseInput(t, root)
		})
	}
	t.Run("hardlink", func(t *testing.T) {
		root := tinyInput(t)
		if err := os.Link(outside+"/package.json", root+"/apps/a/next.config.js"); err != nil {
			t.Fatal(err)
		}
		refuseInput(t, root)
	})
	t.Run("fifo", func(t *testing.T) {
		root := tinyInput(t)
		if err := syscall.Mkfifo(root+"/apps/a/next.config.ts", 0600); err != nil {
			t.Fatal(err)
		}
		refuseInput(t, root)
	})
	t.Run("manifest hardlink", func(t *testing.T) {
		root := tinyInput(t)
		if err := os.Mkdir(root+"/apps/b", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(outside+"/package.json", root+"/apps/b/package.json"); err != nil {
			t.Fatal(err)
		}
		refuseInput(t, root)
	})
}

func TestReadRefusesConflicts(t *testing.T) {
	for _, path := range []string{"npm-shrinkwrap.json", "package-lock.json", "bun.lockb", "bun.lock", "nx.json", "lerna.json", "yarn.lock",
		"apps/a/next.config.cjs", "apps/a/vite.config.ts", "apps/a/requirements.txt", "apps/a/Dockerfile", "apps/a/compose.yaml", "apps/a/Thing.csproj", "apps/a/go.mod", "apps/a/Cargo.toml", "apps/a/composer.json"} {
		t.Run(path, func(t *testing.T) {
			root := tinyInput(t)
			putInput(t, root, path, "")
			refuseInput(t, root)
		})
	}
	root := tinyInput(t)
	for _, data := range []string{"{}", `{"packageManager":"pnpm@"}`, `{"packageManager":"npm@9"}`, `{"packageManager":"pnpm","workspaces":[]}`} {
		putInput(t, root, "package.json", data)
		refuseInput(t, root)
	}
}
