// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const staticIntent = `{"version":1,"applications":[{"domain":"shop.example.test","type":"static","team":"east","project":"shop","environment":"production"}]}`

func compareRegistration(t *testing.T, root, pin, input string, code int, options ...string) string {
	t.Helper()
	before := demoImage(t, root)
	var out, stderr bytes.Buffer
	args := append([]string{"plan", "-", "--static-root", root, "--expect", pin}, options...)
	rc := runManifest(context.Background(), args, strings.NewReader(input), &out, &stderr)
	if rc != code || (out.Len() == 0) == (stderr.Len() == 0) || demoImage(t, root) != before {
		t.Fatalf("workspace change or exit %d (want %d): %s %s", rc, code, &out, &stderr)
	}
	for _, s := range []string{"PRIVATE", "shop", "east", "production", ".example.test", "app.move", "app.create", "--source", root} {
		if strings.Contains(out.String()+stderr.String(), s) {
			t.Fatal("leaked a name, target, action or path")
		}
	}
	return out.String()
}

func staticFixture(t *testing.T) (string, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("ordinary Linux account required")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "PRIVATE")
	return root, demoCommand(t, "demo", root, "--profile", "static")
}

// Create the recorded rows from each pinned Python reference case through
// the actual editor. Assert an exact allowlist, not just a subset of JSON.
func TestManifestStaticReference(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "deliberately-invalid")
	source, err := os.ReadFile("../../internal/manifest/testdata/static_plans.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name, YAML string
			Document   json.RawMessage
			Recorded   []struct{ Domain, Team, Project, Environment string }
		}
	}
	if err = json.Unmarshal(source, &fixture); err != nil {
		t.Fatal(err)
	}
	type outcome struct{ matched, missing, wrong int }
	matrix := map[string]outcome{
		"missing": {0, 1, 0}, "registered": {1, 0, 0}, "wrong-team": {0, 0, 1}, "wrong-project": {0, 0, 1},
		"wrong-environment": {0, 0, 1}, "unknown-team": {0, 1, 0}, "new-owners": {0, 2, 0}, "mixed": {1, 1, 2},
	}
	for _, c := range fixture.Cases {
		want, known := matrix[c.Name]
		if !known {
			t.Fatal("unknown or repeated case")
		}
		delete(matrix, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			root, seed := staticFixture(t)
			pin := demoCommand(t, "edit", root, "--expect", seed, "--", "environment", "create", "PRIVATE", "--team", "east", "--project", "shop", "--slug", "staging")
			for _, a := range c.Recorded {
				pin = demoCommand(t, "edit", root, "--expect", pin, "--", "app", "create", a.Domain, "--type", "static", "--team", a.Team, "--project", a.Project, "--environment", a.Environment)
			}
			complete := want.missing+want.wrong == 0
			check := 1
			if complete {
				check = 0
			}
			expected := fmt.Sprintf(`{"dry_run":true,"inventory":"static-demo","inventory_sha256":"%s","matched":%d,"missing":%d,"wrong_owner":%d,"complete":%t}`+"\n", pin, want.matched, want.missing, want.wrong, complete)
			if got := compareRegistration(t, root, pin, string(c.Document), check, "--check", "--json"); got != expected {
				t.Fatal(got)
			}
			if got := compareRegistration(t, root, pin, c.YAML, 0, "--format=yaml", "--json"); got != expected {
				t.Fatal(got)
			}
		})
	}
	if len(matrix) != 0 {
		t.Fatal("incomplete fixture matrix")
	}
}

func TestManifestStaticReopen(t *testing.T) {
	root, seed := staticFixture(t)
	initial := compareRegistration(t, root, seed, staticIntent, 1, "--check", "--json")
	current := demoCommand(t, "edit", root, "--expect", seed, "--", "app", "create", "shop.example.test", "--type", "static", "--team", "east", "--project", "shop", "--environment", "production")
	if got := compareRegistration(t, root, seed, staticIntent, 1, "--json"); got != "" {
		t.Fatal("stale digest returned a report")
	}
	matched := compareRegistration(t, root, current, staticIntent, 0, "--check")
	if !strings.Contains(matched, "1 matched, 0 missing, 0 wrong owner") {
		t.Fatal(matched)
	}
	wrong := strings.Replace(staticIntent, "east", "default", 1)
	if got := compareRegistration(t, root, current, wrong, 1, "--check"); !strings.Contains(got, "0 matched, 0 missing, 1 wrong owner") || !strings.Contains(got, "Incomplete comparison") {
		t.Fatal(got)
	}
	rolled := demoCommand(t, "rollback", root, "--expect", current, "--to", seed)
	if rolled != seed || initial != compareRegistration(t, root, rolled, staticIntent, 1, "--check", "--json") {
		t.Fatal("rollback did not restore exact comparison")
	}
	if got := compareRegistration(t, root, current, staticIntent, 1, "--json"); got != "" {
		t.Fatal("accepted unselected backup")
	}
}

func TestManifestStaticBoundaries(t *testing.T) {
	root, seed := staticFixture(t)
	if got := checkDemoPlan(t, root, seed, demoIntent, 1, "--json"); got != "" {
		t.Fatal("project comparison accepted static inventory")
	}
	project := filepath.Join(filepath.Dir(root), "project")
	projectPin := demoCommand(t, "demo", project)
	if got := compareRegistration(t, project, projectPin, staticIntent, 1, "--json"); got != "" {
		t.Fatal("static comparison accepted project inventory")
	}
	for _, input := range []string{
		demoIntent, `{"version":1}`, `{"version":1,"applications":[]}`,
		strings.Replace(staticIntent, `"type":"static"`, `"type":"static","source":null`, 1),
		strings.Replace(staticIntent, `"type":"static"`, `"type":"static","env":{"PRIVATE":"PRIVATE"}`, 1),
		strings.Replace(staticIntent, `"type":"static"`, `"type":"static","ssl":false`, 1),
		strings.Replace(staticIntent, ".test", ".org", 1), "version: 1\n",
	} {
		if got := compareRegistration(t, root, seed, input, 1, "--json"); got != "" {
			t.Fatal("unexpected report")
		}
	}
	args := []string{"plan", "-", "--static-root", root, "--expect", seed}
	for _, unknown := range [][]string{
		args[:3], args[:4], args[:5], append(args, "--empty"), append(args, "--static-root", root),
		append(args, "--demo-root", project), append(args, "--expect", seed),
		{"plan", "-", "--demo-root", project, "--static-root", root, "--expect", seed},
		{"validate", "-", "--static-root", root, "--expect", seed},
		{"plan", "-", "--static-root", "relative", "--expect", seed},
		{"plan", "-", "--static-root", root, "--expect", seed[:63]},
	} {
		input := strings.NewReader(staticIntent)
		var out, stderr bytes.Buffer
		rc := runManifest(context.Background(), unknown, input, &out, &stderr)
		if rc != 2 || out.Len() != 0 || stderr.Len() == 0 || input.Len() != len(staticIntent) {
			t.Fatal("invalid flags consumed input")
		}
	}
}
