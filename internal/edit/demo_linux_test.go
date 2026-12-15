// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/projectshape"
	"github.com/salman0ansari/noust-go/internal/state"
)

func demoDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("ordinary user required")
	}
	p := t.TempDir()
	must(t, os.Chmod(p, 0700))
	return filepath.Join(p, "organization")
}

func demoRun(t *testing.T, root string, want int, op string, args ...string) report {
	t.Helper()
	var out, stderr bytes.Buffer
	got := Run(context.Background(), append([]string{op, "--root", root}, args...), &out, &stderr)
	if got != want || (got == 0) != (stderr.Len() == 0) || (got == 0) != (out.Len() > 0) ||
		strings.Contains(stderr.String()+out.String(), root) || strings.Contains(stderr.String()+out.String(), "PRIVATE") {
		t.Fatalf("%s: expected %d, got %d: %s %s", op, want, got, out.String(), stderr.String())
	}
	var result report
	if want == 0 {
		must(t, json.Unmarshal(out.Bytes(), &result))
		if result.Operation != op || !result.Demo || !digest(result.Original) || result.SHA != sum(t, newWorkspace(root).working) ||
			!slices.Contains(result.Backups, result.Original) || !slices.Contains(result.Backups, result.SHA) {
			t.Fatalf("invalid demo report %+v", result)
		}
	}
	return result
}

func demoEdit(t *testing.T, root string, want int, pin string, args ...string) report {
	t.Helper()
	return demoRun(t, root, want, "edit", append([]string{"--expect", pin, "--"}, args...)...)
}

func TestDemoLifecycle(t *testing.T) {
	root := demoDir(t)
	t.Setenv("NOUST_DATA_DIR", "/not-used-in-snapshot-commands")
	demoRun(t, root, 2, "demo", "--from", "/not-used/snapshot.db")
	first := demoRun(t, root, 0, "demo")
	demoRun(t, root, 1, "demo")
	path := newWorkspace(root).working
	seed := bytesOf(t, path)
	if first.Original != first.SHA || first.Previous != "" || len(first.Backups) != 1 {
		t.Fatal(first)
	}
	project := demoEdit(t, root, 0, first.SHA, "project", "create", "Bookshop", "--team", "east", "--slug", "books")
	demoEdit(t, root, 1, first.SHA, "project", "create", "Stale", "--team", "east", "--slug", "old")
	demoEdit(t, root, 1, project.SHA, "environment", "create", "Wrong owner", "--team", "default", "--project", "books", "--slug", "staging")
	env := demoEdit(t, root, 0, project.SHA, "environment", "create", "Staging", "--team", "east", "--project", "books", "--slug", "staging")
	before := bytesOf(t, path)
	for _, args := range [][]string{
		{"project", "rename", "books", "Unspecific"},
		{"environment", "rename", "staging", "Unspecific", "--team", "east"},
		{"environment", "rename", "staging", "Unspecific", "--project", "books"},
		{"team", "rename", "east", "PRIVATE"},
		{"app", "tag", "set", "app.example.test", "test"},
		{"environment", "create", "Duplicate", "--team", "east", "--project", "books", "--slug", "production"},
	} {
		demoEdit(t, root, 1, env.SHA, args...)
	}
	renamed := demoEdit(t, root, 0, env.SHA, "project", "rename", "books", "Books India", "--team", "east")
	qa := demoEdit(t, root, 0, renamed.SHA, "environment", "rename", "staging", "QA", "--team", "east", "--project", "books")
	db, err := state.Open(path)
	must(t, err)
	projects, err := db.ListProjects(context.Background(), "east")
	must(t, err)
	environments, err := db.ListEnvironments(context.Background(), "east", "books")
	must(t, err)
	must(t, db.Close())
	if len(projects) != 2 || projects[0].Name != "Books India" || projects[0].ID != 13 || projects[0].TeamID != 2 ||
		!slices.Equal(projects[0].Environments, []string{"production", "staging"}) ||
		len(environments) != 2 || environments[0].Name != "Production" || environments[1].Name != "QA" ||
		environments[0].CreatedAt != projects[0].CreatedAt || environments[1].ProjectID != 13 {
		t.Fatalf("readback: %+v %+v", projects, environments)
	}
	if len(qa.Backups) != 5 || qa.Previous != renamed.SHA || sum(t, path) != qa.SHA {
		t.Fatal(qa)
	}
	demoRun(t, root, 1, "rollback", "--expect", renamed.SHA, "--to", first.SHA)
	demoRun(t, root, 0, "rollback", "--expect", qa.SHA, "--to", env.SHA)
	if !bytes.Equal(before, bytesOf(t, path)) {
		t.Fatal("rollback did not restore both display names")
	}
	demoRun(t, root, 0, "rollback", "--expect", env.SHA, "--to", first.SHA)
	status := demoRun(t, root, 0, "status")
	if len(status.Backups) != 5 || !bytes.Equal(seed, bytesOf(t, path)) {
		t.Fatal("seed bytes or rollback history changed")
	}
}

type createCase struct {
	Args         []string
	Outcome      string
	ID           int64
	OwnerID      int64 `json:"owner_id"`
	ProductionID int64 `json:"production_id"`
	Shape        projectshape.Creation
}

// Force just the second INSERT of a project to fail, against the same
// generation used for the surrounding reference cases. No production seam.
func failProduction(t *testing.T, path string, c change) {
	t.Helper()
	ctx := context.Background()
	candidate := filepath.Join(t.TempDir(), "failure.db")
	must(t, os.WriteFile(candidate, bytesOf(t, path), 0600))
	db := sqlite(candidate, "mode=rw&_foreign_keys=1&_txlock=immediate")
	defer db.Close()
	conn, err := db.Conn(ctx)
	must(t, err)
	defer conn.Close()
	const check = `SELECT group_concat(name||':'||seq,',') FROM (SELECT name,seq FROM sqlite_sequence ORDER BY name)`
	var before, after string
	must(t, conn.QueryRowContext(ctx, check).Scan(&before))
	rejected := false
	permit := demoAuthorization(c)
	set := func(callback func(int, string, string, string) int) {
		must(t, conn.Raw(func(driver any) error {
			driver.(*sqlite3.SQLiteConn).RegisterAuthorizer(callback)
			return nil
		}))
	}
	set(func(op int, table, column, db string) int {
		if table == "environments" && op == sqlite3.SQLITE_INSERT {
			rejected = true
			return sqlite3.SQLITE_DENY
		}
		return permit(op, table, column, db)
	})
	tx, err := conn.BeginTx(ctx, nil)
	must(t, err)
	if value, err := insertOwner(ctx, tx, c.create); err == nil || value != nil || !rejected {
		t.Fatal("missing forced failure")
	}
	must(t, tx.Rollback())
	set(nil)
	must(t, conn.QueryRowContext(ctx, check).Scan(&after))
	var count int
	must(t, conn.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE slug=?", c.create.Slug).Scan(&count))
	if count != 0 || before != after {
		t.Fatal("partial project or advanced sequence")
	}
}

func TestDemoTeamStoreReference(t *testing.T) {
	root := demoDir(t)
	var oracle struct {
		Cases            []createCase
		ProjectOrder     []int64 `json:"project_order"`
		EnvironmentOrder []int64 `json:"environment_order"`
	}
	must(t, json.Unmarshal(bytesOf(t, "../projectshape/testdata/reference.json"), &oracle))
	path := newWorkspace(root).working
	pin := demoRun(t, root, 0, "demo").SHA
	if len(oracle.Cases) != 16 {
		t.Fatal("missing Python cases")
	}
	for i, v := range oracle.Cases {
		t.Run(fmt.Sprintf("%02d-%s", i, v.Outcome), func(t *testing.T) {
			switch v.Outcome {
			case "invalid":
				demoEdit(t, root, 2, pin, v.Args...)
			case "missing", "duplicate":
				demoEdit(t, root, 1, pin, v.Args...)
			case "rollback":
				c, err := parseChange(v.Args)
				must(t, err)
				failProduction(t, path, c)
			case "created":
				result := demoEdit(t, root, 0, pin, v.Args...)
				if result.SHA == pin || result.Previous != pin {
					t.Fatal("no new generation")
				}
				pin = result.SHA
				values := result.Result.(map[string]any)
				row := values[v.Shape.Kind].(map[string]any)
				parent := "team_id"
				if v.Shape.Kind == "environment" {
					parent = "project_id"
				}
				if row["id"] != float64(v.ID) || row[parent] != float64(v.OwnerID) || row["name"] != v.Shape.Name ||
					row["slug"] != v.Shape.Slug || row["team"] != v.Shape.Team {
					t.Fatalf("wrong owner: %#v", row)
				}
				if v.ProductionID != 0 {
					e := values["production"].(map[string]any)
					if e["id"] != float64(v.ProductionID) || e["project_id"] != row["id"] || e["slug"] != "production" ||
						e["name"] != "Production" || e["created_at"] != row["created_at"] {
						t.Fatal(e)
					}
				} else if values["production"] != nil || row["project"] != v.Shape.Project {
					t.Fatal(values)
				}
			default:
				t.Fatal("unrecognized fixture outcome")
			}
			if sum(t, path) != pin {
				t.Fatal("unexpected generation switch")
			}
		})
	}
	s, err := state.Open(path)
	must(t, err)
	defer s.Close()
	projects, err := s.ListProjects(context.Background(), "")
	must(t, err)
	envs, err := s.ListEnvironments(context.Background(), "", "")
	must(t, err)
	var projIDs, envIDs []int64
	for _, p := range projects {
		projIDs = append(projIDs, p.ID)
	}
	for _, e := range envs {
		envIDs = append(envIDs, e.ID)
	}
	if !slices.Equal(projIDs, oracle.ProjectOrder) || !slices.Equal(envIDs, oracle.EnvironmentOrder) {
		t.Fatal(projIDs, envIDs)
	}
	if status := demoRun(t, root, 0, "status"); len(status.Backups) != 8 {
		t.Fatal(status)
	}
}

// Mutations in this test are only in newly generated throwaway fixtures.
// Confirm that a valid SHA for the bytes cannot authorize a different owner
// graph, an unattested transition, or any account/role/resource attachment.
func TestDemoLineageBoundary(t *testing.T) {
	ctx := context.Background()
	root := demoDir(t)
	first := demoRun(t, root, 0, "demo")
	identity, err := binding(root)
	must(t, err)
	path := newWorkspace(root).working
	firstBytes := bytesOf(t, path)
	if !bytes.Contains(firstBytes, []byte("demo_binding")) {
		t.Fatal("missing synthetic marker")
	}
	d, err := demoFor(ctx, identity)
	must(t, err)
	if d.digest != first.SHA || !bytes.Equal(d.image, firstBytes) {
		t.Fatal("seed not reproducible")
	}
	initial := demoEdit(t, root, 0, first.SHA, "project", "create", "East Books", "--slug", "books", "--team", "east")
	for label, statement := range map[string]string{
		"scope-link":          "CREATE TABLE memberships (scope_id INTEGER); INSERT INTO memberships VALUES (14)",
		"missing-parent":      "UPDATE demo_binding SET parent_sha=printf('%064d',9)",
		"identity":            "UPDATE demo_binding SET identity='foreign'",
		"new-owner":           "UPDATE projects SET team_id=1 WHERE id=13; UPDATE projects SET name='Different' WHERE id=10",
		"unrelated-rename":    "UPDATE environments SET name='Elsewhere' WHERE id=20",
		"production-time":     "UPDATE environments SET created_at=200 WHERE id=23",
		"production-name":     "UPDATE environments SET name='Not default' WHERE id=23",
		"owner-drift":         "UPDATE projects SET created_at=909 WHERE id=10",
		"unexpected-sequence": "UPDATE sqlite_sequence SET seq=20 WHERE name='projects'",
		"invalid-actor":       "UPDATE environments SET created_by='PRIVATE' WHERE id=23",
		"invalid-slug":        "UPDATE projects SET slug='Bad_slug' WHERE id=13",
		"empty-name":          "UPDATE projects SET name='' WHERE id=13",
		"blob":                "UPDATE environments SET name=CAST('Name' AS BLOB) WHERE id=23",
		"removed-label":       "DELETE FROM environments WHERE id=23",
		"marker":              "PRAGMA application_id=0",
	} {
		t.Run(label, func(t *testing.T) {
			d, err := demoFor(ctx, identity)
			must(t, err)
			seed := filepath.Join(t.TempDir(), "seed.db")
			must(t, os.WriteFile(seed, firstBytes, 0400))
			must(t, d.verify(ctx, seed, first.SHA))
			if !d.validHistory() {
				t.Fatal("valid seed refused")
			}
			candidate := filepath.Join(t.TempDir(), "altered.db")
			must(t, os.WriteFile(candidate, bytesOf(t, path), 0600))
			db := sqlite(candidate, "mode=rw&_foreign_keys=1")
			_, err = db.Exec(statement)
			must(t, err)
			must(t, db.Close())
			if d.verify(ctx, candidate, sum(t, candidate)) == nil && d.validHistory() {
				t.Fatal("unexpected lineage accepted")
			}
		})
	}
	if status := demoRun(t, root, 0, "status"); status.SHA != initial.SHA || len(status.Backups) != 2 {
		t.Fatal(status)
	}
}

func TestDemoCannotUpgradeOrImport(t *testing.T) {
	regular := fixture(t, "")
	original := regular.init(t, 0)
	if original.Demo {
		t.Fatal("import marked demo")
	}
	regular.invoke(t, 1, "edit", "--expect", original.SHA, "--", "project", "create", "PRIVATE", "--team", "demo", "--slug", "new")
	regular.invoke(t, 1, "edit", "--expect", original.SHA, "--", "environment", "create", "PRIVATE", "--team", "demo", "--project", "shop", "--slug", "new")
	if status := regular.invoke(t, 0, "status"); status.Demo || len(status.Backups) != 1 || status.SHA != regular.pin {
		t.Fatal(status)
	}

	root := demoDir(t)
	seed := demoRun(t, root, 0, "demo")
	lab := t.TempDir()
	must(t, os.Chmod(lab, 0700))
	path := newWorkspace(root).working
	input := filepath.Join(lab, "snapshot.db")
	must(t, os.WriteFile(input, bytesOf(t, path), 0400))
	demoRun(t, filepath.Join(lab, "not-importable"), 1, "init", "--from", input, "--sha256", seed.SHA)
	if sum(t, input) != seed.SHA {
		t.Fatal("import changed source")
	}

	for _, change := range []struct {
		root    string
		replace func(string) string
	}{
		{regular.root, func(s string) string { return strings.Replace(s, "\n", "\n"+demoMark, 1) }},
		{root, func(s string) string { return strings.Replace(s, demoMark, "", 1) }},
	} {
		markerPath := filepath.Join(change.root, marker)
		before := string(bytesOf(t, markerPath))
		after := change.replace(before)
		if before == after {
			t.Fatal("invalid setup")
		}
		must(t, os.Chmod(markerPath, 0600))
		must(t, os.WriteFile(markerPath, []byte(after), 0600))
		must(t, os.Chmod(markerPath, 0400))
		demoRun(t, change.root, 1, "status")
	}
}

func TestDemoConcurrentEditsAndBranches(t *testing.T) {
	root := demoDir(t)
	first := demoRun(t, root, 0, "demo")
	start := make(chan struct{})
	done := make(chan int, 2)
	for _, slug := range []string{"yellow", "purple"} {
		go func() {
			var out, stderr bytes.Buffer
			<-start
			done <- Run(context.Background(), []string{"edit", "--root", root, "--expect", first.SHA, "--", "project", "create", "Race", "--team", "east", "--slug", slug}, &out, &stderr)
		}()
	}
	close(start)
	if a, b := <-done, <-done; a+b != 1 {
		t.Fatal(a, b)
	}
	next := demoRun(t, root, 0, "status")
	if len(next.Backups) != 2 || next.SHA == first.SHA {
		t.Fatal(next)
	}
	demoRun(t, root, 0, "rollback", "--expect", next.SHA, "--to", first.SHA)
	// A rollback can start a new branch. The inactive branch must remain
	// valid and selectable, even when row IDs overlap between generations.
	fork := demoEdit(t, root, 0, first.SHA, "project", "create", "Branch", "--team", "default", "--slug", "other")
	demoEdit(t, root, 1, fork.SHA, "project", "rename", "other", "Branch", "--team", "default")
	selected := demoRun(t, root, 0, "rollback", "--expect", fork.SHA, "--to", next.SHA)
	if selected.SHA != next.SHA || len(selected.Backups) != 3 {
		t.Fatal(selected)
	}
	// Move a required predecessor out of this synthetic root. Whole-file
	// pin checks alone would still accept the active (descendant) file.
	grandchild := demoEdit(t, root, 0, selected.SHA, "project", "rename", "shop", "New name", "--team", "default")
	w := newWorkspace(root)
	must(t, w.read(context.Background()))
	must(t, os.Rename(w.files[next.SHA], filepath.Join(filepath.Dir(root), "detached.db")))
	demoRun(t, root, 1, "status")
	demoRun(t, root, 1, "rollback", "--expect", grandchild.SHA, "--to", fork.SHA)
	if sum(t, w.working) != grandchild.SHA {
		t.Fatal("changed without verified ancestors")
	}
}

func TestDemoAuthorizer(t *testing.T) {
	project, err := parseChange([]string{"project", "create", "One", "--team", "east", "--slug", "one"})
	must(t, err)
	env, err := parseChange([]string{"environment", "create", "Two", "--team", "east", "--project", "one", "--slug", "two"})
	must(t, err)
	if authorize(sqlite3.SQLITE_INSERT, "projects", "", "main") != sqlite3.SQLITE_DENY ||
		demoAuthorization(env)(sqlite3.SQLITE_INSERT, "projects", "", "main") != sqlite3.SQLITE_DENY {
		t.Fatal("scope widened")
	}
	for _, c := range []change{project, env} {
		auth := demoAuthorization(c)
		for _, entry := range []struct {
			op                int
			table, column, db string
		}{
			{sqlite3.SQLITE_INSERT, "teams", "", "main"},
			{sqlite3.SQLITE_INSERT, "account_roles", "", "main"},
			{sqlite3.SQLITE_INSERT, "app_tags", "", "main"},
			{sqlite3.SQLITE_UPDATE, "demo_binding", "identity", "main"},
			{sqlite3.SQLITE_UPDATE, "projects", "team_id", "main"},
			{sqlite3.SQLITE_DELETE, "environments", "", "main"},
			{sqlite3.SQLITE_READ, "accounts", "role", "main"},
			{sqlite3.SQLITE_INSERT, "environments", "", "other"},
			{sqlite3.SQLITE_CREATE_TABLE, "alternate", "", "main"},
		} {
			if auth(entry.op, entry.table, entry.column, entry.db) != sqlite3.SQLITE_DENY {
				t.Fatalf("allowed %+v", entry)
			}
		}
	}
}
