// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPinnedPythonImpact(t *testing.T) {
	data, err := os.ReadFile("testdata/impact.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string
		Input   Input
		Changed []string
		Report  Report
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 12 {
		t.Fatalf("oracle has %d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			// Input adapter order is not part of the analysis contract.
			for i, j := 0, len(tc.Input.Packages)-1; i < j; i, j = i+1, j-1 {
				tc.Input.Packages[i], tc.Input.Packages[j] = tc.Input.Packages[j], tc.Input.Packages[i]
			}
			for i, j := 0, len(tc.Input.RootFiles)-1; i < j; i, j = i+1, j-1 {
				tc.Input.RootFiles[i], tc.Input.RootFiles[j] = tc.Input.RootFiles[j], tc.Input.RootFiles[i]
			}
			initial, err := json.Marshal(tc.Input)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Impact(context.Background(), tc.Input, tc.Changed)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.Report) {
				left, _ := json.MarshalIndent(got, "", "  ")
				right, _ := json.MarshalIndent(tc.Report, "", "  ")
				t.Fatalf("Go report differs from Python:\ngot:\n%s\nwant:\n%s", left, right)
			}
			final, _ := json.Marshal(tc.Input)
			if string(initial) != string(final) {
				t.Fatal("Impact mutated the caller's input")
			}
		})
	}
}

func TestValidateChanges(t *testing.T) {
	good := []string{"README.md", ".npmrc", "apps/web/lib.ts", "assets/@scope/file", "Foo.ts", "foo.ts", "apps"}
	if err := ValidateChanges(good); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][]string{
		nil,
		{},
		{""},
		{"/etc/secret"},
		{"../unsafe"},
		{"apps/web/../unsafe"},
		{"./apps/web"},
		{"apps//web"},
		{"apps/web/"},
		{"C:/file.ts"},
		{"\\server\\repo"},
		{"apps/web/tmp file.ts"},
		{"apps/*"},
		{"apps/[abc]"},
		{"apps/xx?.ts"},
		{"apps/web\x00.js"},
		{"apps/web\n.js"},
		{"apps/web\xff.js"},
		{".git/config"},
		{"nested/.GiT/config"},
		{".hg/contents"},
		{"nested/.svn/config"},
		{"http://example.test"},
		{"same", "same"},
		{strings.Repeat("x", MaxPath+1)},
		make([]string, MaxChanges+1),
	} {
		if err := ValidateChanges(tc); !errors.Is(err, ErrChanges) {
			t.Fatalf("accepted invalid changed list %q: %v", tc, err)
		}
	}
	boundary := make([]string, MaxChanges)
	for i := range boundary {
		boundary[i] = fmt.Sprintf("file%03d", i)
	}
	boundary[0] = strings.Repeat("x", MaxPath)
	if err := ValidateChanges(boundary); err != nil {
		t.Fatal(err)
	}
}

func profile() Input {
	return Input{
		Tool: "pnpm", PackageManager: "pnpm",
		RootFiles: []string{"pnpm-workspace.yaml", "pnpm-lock.yaml", "package.json"},
		Packages: []Package{
			{Name: "app", Directory: "apps/web", HasStart: true, Dependencies: []string{"lib"}},
			{Name: "lib", Directory: "packages/lib", HasMain: true, Dependencies: []string{"app"}},
		},
	}
}

func TestImpactRefusesIncompleteAndUnsupportedGraphs(t *testing.T) {
	testCases := []struct {
		name   string
		mutate func(*Input)
	}{
		{"duplicate-name", func(in *Input) { in.Packages[1].Name = in.Packages[0].Name }},
		{"duplicate-dir", func(in *Input) { in.Packages[1].Directory = in.Packages[0].Directory }},
		{"absolute-directory", func(in *Input) { in.Packages[0].Directory = "/apps/web" }},
		{"dot-directory", func(in *Input) { in.Packages[0].Directory = "apps/../web" }},
		{"overdepth", func(in *Input) { in.Packages[0].Directory = "a/b/c/d/e" }},
		{"generated-directory", func(in *Input) { in.Packages[0].Directory = "packages/node_modules/web" }},
		{"glob-directory", func(in *Input) { in.Packages[0].Directory = "apps/web*" }},
		{"absent-name", func(in *Input) { in.Packages[0].Name = "" }},
		{"unsafe-name", func(in *Input) { in.Packages[0].Name = "app\x1b" }},
		{"too-many-packages", func(in *Input) { in.Packages = make([]Package, MaxPackages+1) }},
		{"duplicate-dep", func(in *Input) { in.Packages[0].Dependencies = []string{"x", "x"} }},
		{"unsafe-dep", func(in *Input) { in.Packages[0].Dependencies = []string{"@../foo"} }},
		{"primary-not-in-union", func(in *Input) { in.Packages[0].PrimaryDependencies = []string{"absent"} }},
		{"runtime-not-in-primary", func(in *Input) { in.Packages[0].RuntimeDependencies = []string{"lib"} }},
		{"too-many-dependencies", func(in *Input) { in.Packages[0].Dependencies = make([]string, maxDeps+1) }},
		{"out-of-profile-framework", func(in *Input) { in.Packages[0].Dependencies = append(in.Packages[0].Dependencies, "vite") }},
		{"next-only-in-peer-or-optional", func(in *Input) { in.Packages[0].Dependencies = append(in.Packages[0].Dependencies, "next") }},
		{"missing-pnpm-root", func(in *Input) { in.RootFiles = []string{"package.json"} }},
		{"turbo-without-marker", func(in *Input) { in.Tool = "turborepo" }},
		{"nx-root", func(in *Input) { in.RootFiles = append(in.RootFiles, "nx.json") }},
		{"unknown-root-file", func(in *Input) { in.RootFiles = append(in.RootFiles, ".env") }},
		{"duplicate-root-file", func(in *Input) { in.RootFiles = append(in.RootFiles, "package.json") }},
		{"wrong-manager", func(in *Input) { in.PackageManager = "npm" }},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			in := profile()
			tc.mutate(&in)
			got, err := Impact(context.Background(), in, []string{"packages/lib/value.js"})
			if !errors.Is(err, ErrGraph) || !reflect.DeepEqual(got, Report{}) {
				t.Fatalf("unsupported graph yielded %#v, %v", got, err)
			}
		})
	}
}

func TestImpactBoundsAndAtomicCancellation(t *testing.T) {
	in := profile()
	in.Packages, in.RootFiles = nil, []string{"pnpm-workspace.yaml"}
	empty, err := Impact(context.Background(), in, []string{"README.md"})
	if err != nil || empty.Workspaces == nil || len(empty.Workspaces) != 0 {
		t.Fatalf("empty workspace result = %#v, %v", empty, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := Impact(ctx, profile(), []string{"packages/lib/value.js"})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, Report{}) {
		t.Fatalf("cancelled analysis yielded %#v, %v", got, err)
	}
	in = profile()
	for i := 0; i < MaxPackages-2; i++ {
		name := fmt.Sprintf("lib-%03d", i)
		in.Packages = append(in.Packages, Package{Name: name, Directory: "packages/" + name})
		in.Packages[0].Dependencies = append(in.Packages[0].Dependencies, name)
	}
	got, err = Impact(context.Background(), in, []string{"packages/lib/value.js"})
	if !errors.Is(err, ErrGraph) || !reflect.DeepEqual(got, Report{}) {
		t.Fatalf("graph beyond deployer watch limit yielded %#v, %v", got, err)
	}
	got, err = Impact(context.Background(), profile(), []string{"p\na"})
	if !errors.Is(err, ErrChanges) || !reflect.DeepEqual(got, Report{}) {
		t.Fatalf("invalid changes yielded %#v, %v", got, err)
	}
}
