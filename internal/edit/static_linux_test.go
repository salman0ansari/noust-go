// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/state"
)

func appArgs(domain, team, project, env string) []string {
	return []string{"app", "create", domain, "--team", team, "--project", project, "--environment", env, "--type", "static"}
}

func staticStart(t *testing.T, root string) report {
	t.Helper()
	seed := demoRun(t, root, 0, "demo", "--profile", "static")
	if seed.Profile != "static" || seed.SHA != seed.Original || len(seed.Backups) != 1 {
		t.Fatal(seed)
	}
	return seed
}

func TestStaticDemoStoreReference(t *testing.T) {
	root := demoDir(t)
	ctx := context.Background()
	seed := staticStart(t, root)
	path := newWorkspace(root).working
	first := bytesOf(t, path)
	var oracle struct {
		Created []struct {
			Args           []string
			Owner          appshape.Owner
			Record         appshape.Record
			AppID          int64  `json:"app_id"`
			PrimaryID      int64  `json:"primary_id"`
			Created        string `json:"created_at"`
			PrimaryCreated string `json:"primary_created_at"`
		}
	}
	must(t, json.Unmarshal(bytesOf(t, "../appshape/testdata/reference.json"), &oracle))
	if len(oracle.Created) != 3 {
		t.Fatal("missing Python fixture")
	}
	pin := seed.SHA
	for _, c := range oracle.Created {
		next := demoEdit(t, root, 0, pin, c.Args...)
		result := next.Result.(map[string]any)
		if next.Profile != "static" || next.Previous != pin || result["app_id"] != float64(c.AppID) || result["primary_id"] != float64(c.PrimaryID) ||
			result["domain"] != c.Record.Domain || result["team"] != c.Owner.Team || result["project"] != c.Owner.Project ||
			result["environment"] != c.Owner.Environment || result["deployed"] != false || result["healthy"] != nil {
			t.Fatal(next)
		}
		pin = next.SHA
		// A collision must not leave a second app or advance either sequence.
		demoEdit(t, root, 1, pin, c.Args...)
	}
	w := newWorkspace(root)
	must(t, w.read(ctx))
	if w.active != pin || len(w.files) != 4 || !w.demo.static {
		t.Fatal("registration history")
	}
	records := w.demo.history[w.active].apps
	db := sqlite(path, "mode=ro&immutable=1&_query_only=1")
	for i, c := range oracle.Created {
		if records[i] != c.Record {
			t.Fatalf("row %d: %+v", i, records[i])
		}
		var at, updated, primaryAt string
		must(t, db.QueryRowContext(ctx, `SELECT a.created_at,a.updated_at,d.created_at
            FROM apps a JOIN domains d ON d.app_id=a.id AND d.domain=a.domain
            WHERE a.id=? AND d.id=?`, c.AppID, c.PrimaryID).Scan(&at, &updated, &primaryAt))
		if at != c.Created || at != updated || primaryAt != c.PrimaryCreated {
			t.Fatal("fixture clock mismatch")
		}
	}
	must(t, db.Close())
	store, err := state.Open(path)
	must(t, err)
	if !store.StaticDemo() {
		t.Fatal("profile not recognized")
	}
	for _, c := range oracle.Created {
		app, err := store.GetApp(ctx, c.Record.Domain)
		must(t, err)
		if app.Team == nil || *app.Team != c.Owner.Team || app.Project == nil || *app.Project != c.Owner.Project ||
			app.Environment == nil || *app.Environment != c.Owner.Environment || !app.IsStatic || app.SSLEnabled ||
			app.Source != nil || app.WebhookEnabled || app.Path != "" || app.StoredStatus != "unknown" || app.DeployedAt != nil || app.Port != nil {
			t.Fatal("wrong scope or unintended site configuration")
		}
		domains, err := store.ListDomains(ctx, c.Record.Domain)
		must(t, err)
		if domains.SynthesizedPrimary || len(domains.Items) != 1 || !domains.Items[0].Enabled ||
			domains.Items[0].Domain != c.Record.Domain || domains.Items[0].Kind != "primary" {
			t.Fatal(domains)
		}
	}
	must(t, store.Close())
	demoRun(t, root, 0, "rollback", "--expect", pin, "--to", seed.SHA)
	if !bytes.Equal(first, bytesOf(t, path)) {
		t.Fatal("rollback did not match original bytes")
	}
}

func TestStaticDemoProfileSeparation(t *testing.T) {
	root := demoDir(t)
	for _, flags := range [][]string{
		{"--profile", "v1"}, {"--profile", "STATIC"}, {"--profile", "static", "--from", "/fake/snapshot.db"},
		{"--profile", "static", "--profile", "static"}, {"--profile", ""},
	} {
		demoRun(t, root, 2, "demo", flags...)
	}
	v1 := demoRun(t, root, 0, "demo")
	args := appArgs("shop.example.test", "east", "shop", "production")
	demoEdit(t, root, 1, v1.SHA, args...)
	demoRun(t, root, 1, "demo", "--profile", "static")
	demoRun(t, root, 2, "status", "--profile", "static")
	if got := demoRun(t, root, 0, "status"); got.Profile != "" || got.SHA != v1.SHA || len(got.Backups) != 1 {
		t.Fatal(got)
	}
	s := fixture(t, "")
	regular := s.init(t, 0)
	s.invoke(t, 1, append([]string{"edit", "--expect", regular.SHA, "--"}, args...)...)
	if got := s.invoke(t, 0, "status"); got.Profile != "" || got.SHA != s.pin || len(got.Backups) != 1 {
		t.Fatal(got)
	}
	lab := demoDir(t)
	v2 := staticStart(t, lab)
	if _, err := (DemoPin{lab, v2.SHA}).Owners(context.Background()); err == nil {
		t.Fatal("accepted as empty owner-only inventory")
	}
	for _, invalid := range [][]string{
		appArgs("shop.example.com", "east", "shop", "production"),
		appArgs("https://shop.example.test", "east", "shop", "production"),
		append(args, "--source", "PRIVATE"),
		append(args, "--path", "/not-a-site"),
		append(args, "--type", "node"),
		args[:len(args)-2],
	} {
		demoEdit(t, lab, 2, v2.SHA, invalid...)
	}
	demoEdit(t, lab, 1, v2.SHA, appArgs("shop.test", "east", "default", "production")...)
	if got := demoRun(t, lab, 0, "status"); len(got.Backups) != 1 || got.SHA != v2.SHA {
		t.Fatal(got)
	}

	src := filepath.Join(filepath.Dir(lab), "snapshot.db")
	must(t, os.WriteFile(src, bytesOf(t, newWorkspace(lab).working), 0400))
	demoRun(t, demoDir(t), 1, "init", "--from", src, "--sha256", v2.SHA)
}

func TestStaticDemoConcurrentDomain(t *testing.T) {
	root := demoDir(t)
	seed := staticStart(t, root)
	initial := bytesOf(t, newWorkspace(root).working)
	start := make(chan struct{})
	type outcome struct {
		code        int
		out, stderr string
		team        string
	}
	done := make(chan outcome, 2)
	for _, team := range []string{"default", "east"} {
		go func() {
			var out, stderr bytes.Buffer
			args := append([]string{"edit", "--root", root, "--expect", seed.SHA, "--"}, appArgs("shared.example.test", team, "shop", "production")...)
			<-start
			code := Run(context.Background(), args, &out, &stderr)
			done <- outcome{code, out.String(), stderr.String(), team}
		}()
	}
	close(start)
	winner, loser := <-done, <-done
	if winner.code != 0 {
		winner, loser = loser, winner
	}
	if winner.code != 0 || winner.stderr != "" || loser.code != 1 || loser.out != "" || loser.stderr == "" {
		t.Fatal(winner, loser)
	}
	next := demoRun(t, root, 0, "status")
	if len(next.Backups) != 2 || next.SHA == seed.SHA {
		t.Fatal(next)
	}
	demoEdit(t, root, 1, seed.SHA, appArgs("another.example.test", loser.team, "shop", "production")...)
	demoEdit(t, root, 1, next.SHA, appArgs("SHARED.EXAMPLE.TEST", loser.team, "shop", "production")...)
	if got := demoRun(t, root, 0, "status"); got.SHA != next.SHA || len(got.Backups) != 2 {
		t.Fatal(got)
	}
	db, err := state.Open(newWorkspace(root).working)
	must(t, err)
	stored, err := db.ListApps(context.Background(), state.AppFilter{})
	must(t, err)
	must(t, db.Close())
	if len(stored.Apps) != 1 || stored.Apps[0].Team == nil || *stored.Apps[0].Team != winner.team {
		t.Fatal("lost reservation")
	}
	demoRun(t, root, 0, "rollback", "--expect", next.SHA, "--to", seed.SHA)
	if !bytes.Equal(initial, bytesOf(t, newWorkspace(root).working)) {
		t.Fatal("wrong rollback")
	}
}

func TestStaticDemoRejectedPrimary(t *testing.T) {
	root := demoDir(t)
	seed := staticStart(t, root)
	source := newWorkspace(root).working
	candidate := filepath.Join(t.TempDir(), "trial.db")
	must(t, os.WriteFile(candidate, bytesOf(t, source), 0600))
	ctx := context.Background()
	db := sqlite(candidate, "mode=rw&_foreign_keys=1&_txlock=immediate")
	defer db.Close()
	conn, err := db.Conn(ctx)
	must(t, err)
	defer conn.Close()
	args := appArgs("site.example.test", "east", "shop", "production")
	c, err := parseChange(args)
	must(t, err)
	permit := demoAuthorization(c)
	for _, table := range []string{"accounts", "account_roles", "services", "app_tags", "projects", "environments", "deployments"} {
		if permit(sqlite3.SQLITE_INSERT, table, "", "main") != sqlite3.SQLITE_DENY {
			t.Fatal(table)
		}
	}
	for _, target := range []string{"apps", "domains"} {
		if authorize(sqlite3.SQLITE_INSERT, target, "", "main") != sqlite3.SQLITE_DENY ||
			permit(sqlite3.SQLITE_DELETE, target, "", "main") != sqlite3.SQLITE_DENY ||
			permit(sqlite3.SQLITE_UPDATE, target, "domain", "main") != sqlite3.SQLITE_DENY {
			t.Fatal(target)
		}
	}
	denied := false
	set := func(fn func(int, string, string, string) int) {
		must(t, conn.Raw(func(driver any) error { driver.(*sqlite3.SQLiteConn).RegisterAuthorizer(fn); return nil }))
	}
	set(func(op int, table, column, db string) int {
		if op == sqlite3.SQLITE_INSERT && table == "domains" {
			denied = true
			return sqlite3.SQLITE_DENY
		}
		return permit(op, table, column, db)
	})
	tx, err := conn.BeginTx(ctx, nil)
	must(t, err)
	if v, err := insertStatic(ctx, tx, c.app); err == nil || v != nil || !denied {
		t.Fatal("did not reach primary refusal")
	}
	must(t, tx.Rollback())
	set(nil)
	var n int
	must(t, conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM apps)+(SELECT count(*) FROM domains)+
      (SELECT count(*) FROM sqlite_sequence WHERE name IN ('apps','domains'))`).Scan(&n))
	if n != 0 || sum(t, source) != seed.SHA {
		t.Fatal("partial application or consumed ID")
	}
	if next := demoEdit(t, root, 0, seed.SHA, args...); next.Result.(map[string]any)["app_id"] != float64(1) {
		t.Fatal(next)
	}
}

func TestStaticDemoRetainedHistory(t *testing.T) {
	root := demoDir(t)
	ctx := context.Background()
	seed := staticStart(t, root)
	first := demoEdit(t, root, 0, seed.SHA, appArgs("first.test", "default", "shop", "production")...)
	second := demoEdit(t, root, 0, first.SHA, appArgs("second.test", "east", "shop", "production")...)
	w := newWorkspace(root)
	must(t, w.read(ctx))
	if second.SHA != w.active || len(w.files) != 3 {
		t.Fatal("invalid setup")
	}
	for label, update := range map[string]string{
		"unlinked":           "DELETE FROM domains WHERE id=1",
		"wrong-primary":      "UPDATE domains SET domain='other.test' WHERE id=1",
		"not-test":           "UPDATE apps SET domain='other.invalid' WHERE id=1;UPDATE domains SET domain='other.invalid' WHERE id=1",
		"wrong-environment":  "UPDATE apps SET environment_id=21 WHERE id=2",
		"moved-previous-app": "UPDATE apps SET environment_id=22,project_id=12 WHERE id=1",
		"sequence":           "UPDATE sqlite_sequence SET seq=5 WHERE name='domains'",
		"changed-clock":      "UPDATE domains SET created_at='2026-02-01T00:00:00+00:00' WHERE id=1",
		"new-owner-edit":     "UPDATE environments SET name='Reassigned' WHERE id=22",
		"extra-table":        "CREATE TABLE roles(id INTEGER PRIMARY KEY)",
		"marker-id":          "PRAGMA application_id=0",
		"marker-row":         "DELETE FROM demo_static_v2",
		"transplant":         "UPDATE demo_binding SET identity='different'",
	} {
		t.Run(label, func(t *testing.T) {
			d, err := demoForProfile(ctx, w.identity, true)
			must(t, err)
			for _, pin := range []string{seed.SHA, first.SHA} {
				must(t, d.verify(ctx, w.files[pin], pin))
			}
			if !d.validHistory() {
				t.Fatal("valid chain refused")
			}
			path := filepath.Join(t.TempDir(), "isolated.db")
			must(t, os.WriteFile(path, bytesOf(t, w.working), 0600))
			db := sqlite(path, "mode=rw&_foreign_keys=1")
			_, err = db.Exec(update)
			must(t, err)
			must(t, db.Close())
			if err = d.verify(ctx, path, sum(t, path)); err == nil && d.validHistory() {
				t.Fatal("accepted mutated generation")
			}
			if label == "marker-id" {
				if s, err := state.Open(path); err == nil {
					s.Close()
					t.Fatal("downgraded synthetic catalog")
				}
			}
		})
	}
	if sum(t, w.working) != second.SHA {
		t.Fatal("changed selected generation")
	}
}
