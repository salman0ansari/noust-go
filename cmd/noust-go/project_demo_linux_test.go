// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Exercise the same dispatch and directory switch as the documented shell
// recipe. Neither a Python seed nor an existing operator state is required.
func TestProjectDemoCLI(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("ordinary Linux account required")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "store")
	t.Setenv("NOUST_DATA_DIR", root)
	invoke := func(code int, v any, args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		got := run(context.Background(), args, &out, &stderr)
		if got != code || (got == 0) != (stderr.Len() == 0) || (got == 0) != (out.Len() > 0) || bytes.Contains(out.Bytes(), []byte(root)) {
			t.Fatalf("%v: exit %d, stdout=%s stderr=%s", args, got, out.String(), stderr.String())
		}
		if code == 0 {
			if err := json.Unmarshal(out.Bytes(), v); err != nil {
				t.Fatal(err)
			}
		}
	}
	var generation struct {
		Demo    bool
		SHA     string `json:"sha256"`
		Backups []string
	}
	invoke(0, &generation, "snapshot", "demo", "--root", root)
	if !generation.Demo || len(generation.SHA) != 64 || len(generation.Backups) != 1 {
		t.Fatal(generation)
	}
	seed := generation.SHA
	read := func() []byte {
		b, err := os.ReadFile(filepath.Join(root, "state", "noust.db"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	initial := read()
	apply := func(code int, pin string, change ...string) {
		t.Helper()
		invoke(code, &generation, append([]string{"snapshot", "edit", "--root", root, "--expect", pin, "--"}, change...)...)
	}
	apply(0, seed, "project", "create", "Books", "--team", "east", "--slug", "books")
	project := generation.SHA
	apply(1, seed, "environment", "create", "Staging", "--team", "east", "--project", "books", "--slug", "staging")
	apply(0, project, "environment", "create", "Staging", "--team", "east", "--project", "books", "--slug", "staging")
	apply(0, generation.SHA, "environment", "rename", "staging", "QA", "--team", "east", "--project", "books")
	apply(0, generation.SHA, "project", "rename", "books", "Books India", "--team", "east")
	apply(2, generation.SHA, "project", "create", "Missing team", "--slug", "missing")
	invoke(2, nil, "project", "create", "Outside", "--team", "east", "--slug", "outside")
	beforeRead := read()
	var projects struct {
		Projects []struct {
			ID               int
			Slug, Team, Name string
			Environments     []string
		}
	}
	invoke(0, &projects, "project", "list", "--team", "east", "--json")
	if len(projects.Projects) != 2 {
		t.Fatal(projects)
	}
	p := projects.Projects[0]
	if p.ID != 13 || p.Slug != "books" || p.Team != "east" || p.Name != "Books India" ||
		!slices.Equal(p.Environments, []string{"production", "staging"}) {
		t.Fatal(p)
	}
	var envs struct {
		Environments []struct {
			ID                        int
			Slug, Team, Project, Name string
		}
	}
	invoke(0, &envs, "environment", "list", "--team", "east", "--project", "books", "--json")
	if len(envs.Environments) != 2 || envs.Environments[0].ID != 23 || envs.Environments[0].Slug != "production" ||
		envs.Environments[1].Slug != "staging" || envs.Environments[1].Name != "QA" {
		t.Fatal(envs)
	}
	invoke(0, &envs, "environment", "list", "--team", "default", "--project", "books", "--json")
	if len(envs.Environments) != 0 || !bytes.Equal(beforeRead, read()) {
		t.Fatal("scope leak or unexpected write")
	}
	invoke(0, &generation, "snapshot", "rollback", "--root", root, "--expect", generation.SHA, "--to", seed)
	if !generation.Demo || generation.SHA != seed || len(generation.Backups) != 5 || !bytes.Equal(initial, read()) {
		t.Fatal(generation)
	}
}
