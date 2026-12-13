// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const demoIntent = `{"version":1,"projects":[{"team":"east","project":"books","environments":["production","staging"]}]}`
const demoYAML = `version: 1
projects:
  - team: east
    project: books
    environments: [production, staging]
`

func demoCommand(t *testing.T, op, root string, args ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	c := append([]string{"snapshot", op, "--root", root}, args...)
	if code := run(context.Background(), c, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("%s: %d, %s", op, code, &stderr)
	}
	var r struct {
		SHA string `json:"sha256"`
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.SHA) != 64 {
		t.Fatal("invalid generation")
	}
	return r.SHA
}

// Include the original marker, every backup, active file, modes and mtimes.
// No report, lock file, WAL or scratch space should appear in the root.
func demoImage(t *testing.T, root string) string {
	t.Helper()
	var image strings.Builder
	if err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&image, "%s:%s:%d;", path, fi.Mode(), fi.ModTime().UnixNano())
		if !e.IsDir() {
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&image, "%x;", sha256.Sum256(content))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return image.String()
}

func checkDemoPlan(t *testing.T, root, pin, raw string, code int, args ...string) string {
	t.Helper()
	before := demoImage(t, root)
	c := append([]string{"plan", "-", "--demo-root", root, "--expect", pin}, args...)
	var out, stderr bytes.Buffer
	rc := runManifest(context.Background(), c, strings.NewReader(raw), &out, &stderr)
	if rc != code || (out.Len() == 0) == (stderr.Len() == 0) || demoImage(t, root) != before {
		t.Fatalf("changed workspace or exit %d (wanted %d): %s %s", rc, code, &out, &stderr)
	}
	for _, s := range []string{"PRIVATE", "books", "east", "staging", root} {
		if strings.Contains(out.String()+stderr.String(), s) {
			t.Fatal("unexpected identifier in terminal output")
		}
	}
	return out.String()
}

func TestManifestDemoSequence(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("ordinary Linux account required")
	}
	t.Setenv("NOUST_DATA_DIR", "deliberately-invalid")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "PRIVATE workspace")
	seed := demoCommand(t, "demo", root)
	// Pinned Noust 4.3.0 Plan.digest: SHA-256 of compact, ordered
	// [kind,target,summary,elevated] tuples, not the source or generation.
	digests := []string{
		"4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945",
		"f6c7c7478ac1983bda9a85313f95cc1846125d22a8e812565cef7053390da90b",
		"bb0b062de2082a478b8e390aacd7cdb18b5dd34466bd130a7cfc97561fc33ea8",
	}
	preview := func(pin string, changes int) string {
		t.Helper()
		exit := 0
		if changes > 0 {
			exit = 2
		}
		got := checkDemoPlan(t, root, pin, demoIntent, exit, "--check", "--json")
		if got != checkDemoPlan(t, root, pin, demoYAML, 0, "--format=yaml", "--json") {
			t.Fatal("JSON/YAML mismatch")
		}
		var r manifestPreview
		if err := json.Unmarshal([]byte(got), &r); err != nil || r.Inventory != "demo" || r.InventorySHA != pin ||
			!r.DryRun || !r.Complete || r.Changes != changes || r.Digest != digests[changes] || len(r.Counts) != changes ||
			(r.Counts["project.create"] == 1) != (changes == 2) || (r.Counts["environment.create"] == 1) != (changes >= 1) ||
			r.Unverified+r.Unmanaged+r.Elevated+r.Warnings != 0 {
			t.Fatal(got)
		}
		return got
	}
	original := preview(seed, 2)
	withProject := demoCommand(t, "edit", root, "--expect", seed, "--", "project", "create", "PRIVATE", "--team", "east", "--slug", "books")
	if got := checkDemoPlan(t, root, seed, demoIntent, 1, "--json"); got != "" {
		t.Fatal("accepted stale generation")
	}
	preview(withProject, 1)
	staged := demoCommand(t, "edit", root, "--expect", withProject, "--", "environment", "create", "PRIVATE", "--team", "east", "--project", "books", "--slug", "staging")
	preview(staged, 0)
	if got := checkDemoPlan(t, root, staged, demoIntent, 0); !strings.Contains(got, "Synthetic project inventory (dry run): 0 changes") {
		t.Fatal(got)
	}
	// Same slug, different parent. A missing team never counts as complete.
	other := checkDemoPlan(t, root, staged, strings.ReplaceAll(demoIntent, "east", "default"), 2, "--json", "--check")
	if !strings.Contains(other, `"changes":2`) {
		t.Fatal(other)
	}
	unknown := checkDemoPlan(t, root, staged, strings.ReplaceAll(demoIntent, "east", "absent"), 1, "--json", "--check")
	if !strings.Contains(unknown, `"complete":false`) || !strings.Contains(unknown, `"warnings":1`) {
		t.Fatal(unknown)
	}
	restored := demoCommand(t, "rollback", root, "--expect", staged, "--to", seed)
	if restored != seed || preview(restored, 2) != original {
		t.Fatal("restored state did not reproduce original report")
	}
	for _, invalid := range []string{manifestSample, `{"version":1}`, strings.Replace(demoIntent, "projects", "PRIVATE", 1), strings.Replace(demoIntent, "{", `{"applications":[],`, 1)} {
		if got := checkDemoPlan(t, root, seed, invalid, 1, "--json"); got != "" {
			t.Fatal("invalid selection returned success")
		}
	}
}

func TestManifestDemoArguments(t *testing.T) {
	pin := strings.Repeat("a", 64)
	base := []string{"plan", "-", "--demo-root", "/private", "--expect", pin}
	for _, a := range [][]string{
		base[:3], base[:4], base[:5],
		{"plan", "-", "--expect", pin},
		{"plan", "-", "--demo-root", "relative", "--expect", pin},
		{"plan", "-", "--demo-root", "/private/../other", "--expect", pin},
		{"plan", "-", "--demo-root", "/private", "--expect", strings.ToUpper(pin)},
		{"plan", "-", "--demo-root", "/private", "--expect", pin[:63]},
		{"validate", "-", "--demo-root", "/private", "--expect", pin},
		append(base, "--empty"),
		append(base, "--expect", pin),
		append(base, "--demo-root", "/private"),
	} {
		in := strings.NewReader(demoIntent)
		var out, stderr bytes.Buffer
		got := runManifest(context.Background(), a, in, &out, &stderr)
		if got != 2 || in.Len() != len(demoIntent) || out.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("unexpected argument handling: %v", a)
		}
	}
	if _, ok := parseManifest([]string{"plan", "--expect", pin, "-", "--demo-root", "/private", "--check", "--json"}); !ok {
		t.Fatal("flag order")
	}
}

// Build a legitimate import from the repository's synthetic v18 fixture.
// Even a correct pin must not select it for demo-only comparison.
func TestManifestDemoImportRefusal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("ordinary Linux account required")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "snapshot.db")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../internal/state/testdata/snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture) + "\nALTER TABLE app_tags ADD COLUMN created_at TEXT;"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(original))
	root := filepath.Join(dir, "imported")
	if got := demoCommand(t, "init", root, "--from", file, "--sha256", pin); got != pin {
		t.Fatal("import failed")
	}
	if got := checkDemoPlan(t, root, pin, demoIntent, 1, "--json"); got != "" {
		t.Fatal("ordinary import accepted")
	}
	if got := compareRegistration(t, root, pin, staticIntent, 1, "--json"); got != "" {
		t.Fatal("ordinary import accepted by static comparison")
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("changed import")
	}
}
