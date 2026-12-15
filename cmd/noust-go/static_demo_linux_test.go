// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStaticDemoCLI(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("ordinary Linux account required")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "demo")
	t.Setenv("NOUST_DATA_DIR", root)
	seed := demoCommand(t, "demo", root, "--profile", "static")
	project := demoCommand(t, "edit", root, "--expect", seed, "--", "project", "create", "Books", "--team", "east", "--slug", "books")
	stage := demoCommand(t, "edit", root, "--expect", project, "--", "environment", "create", "Staging", "--team", "east", "--project", "books", "--slug", "staging")
	domain := "books.example.test"
	create := func(pin string) string {
		return demoCommand(t, "edit", root, "--expect", pin, "--", "app", "create", domain, "--type", "static", "--team", "east", "--project", "books", "--environment", "staging")
	}
	location := filepath.Join(root, "state", "noust.db")
	before, err := os.ReadFile(location)
	if err != nil {
		t.Fatal(err)
	}
	pin := create(stage)
	if pin == stage {
		t.Fatal("missing registration")
	}
	original := demoImage(t, root)
	read := func(args ...string) map[string]any {
		t.Helper()
		var out, stderr bytes.Buffer
		jsonArgs := append([]string{"--json"}, args...)
		if code := run(context.Background(), jsonArgs, &out, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("%v %s", args, &stderr)
		}
		var value map[string]any
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["demo"] != true || value["profile"] != "static" || value["deployed"] != false {
			t.Fatal(&out)
		}
		out.Reset()
		if code := run(context.Background(), args, &out, &stderr); code != 0 || !strings.Contains(out.String(), "not deployed") ||
			strings.Contains(out.String(), "Deployed Applications") {
			t.Fatal(&out)
		}
		return value
	}
	list := read("list", "--team", "east", "--project", "books", "--env", "staging")
	items := list["items"].([]any)
	if len(items) != 1 {
		t.Fatal(items)
	}
	item := items[0].(map[string]any)
	if health, ok := item["healthy"]; !ok || health != nil || item["domain"] != domain || item["status"] != "Not deployed" ||
		item["port"] != nil || item["ssl_enabled"] != false || item["environment"] != "staging" {
		t.Fatal(item)
	}
	if got := read("list", "--team", "default"); len(got["items"].([]any)) != 0 {
		t.Fatal(got)
	}
	summary := read("status", domain)
	app := summary["app"].(map[string]any)
	if health, ok := summary["healthy"]; !ok || health != nil || app["path"] != "" || app["service"] != nil || app["source"] != nil ||
		app["is_static"] != true || app["site"] != nil || app["status"] != "unknown" || app["deployed_at"] != nil {
		t.Fatal(app)
	}
	domains := read("domain", "list", domain)
	rows := domains["items"].([]any)
	if len(rows) != 1 || domains["synthesized_primary"] != false || rows[0].(map[string]any)["kind"] != "primary" ||
		rows[0].(map[string]any)["enabled"] != true {
		t.Fatal(domains)
	}
	projects := read("project", "list", "--team", "east")["projects"].([]any)
	if projects[0].(map[string]any)["resources"].(map[string]any)["apps"] != float64(1) {
		t.Fatal(projects)
	}

	// A refused profile exits before touching a token file or binding a
	// console port. An inventory-only manifest must not silently drop apps.
	var out, stderr bytes.Buffer
	code := run(context.Background(), []string{"web", "start", "--token-file", filepath.Join(dir, "nonexistent")}, &out, &stderr)
	if code != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "static demos are CLI-only") {
		t.Fatal(code, &out, &stderr)
	}
	if got := checkDemoPlan(t, root, pin, demoIntent, 1, "--json"); got != "" {
		t.Fatal("accepted v2 as owner-only plan")
	}
	if demoImage(t, root) != original {
		t.Fatal("readback changed files")
	}

	restored := demoCommand(t, "rollback", root, "--expect", pin, "--to", stage)
	after, err := os.ReadFile(location)
	if err != nil || restored != stage || !bytes.Equal(after, before) {
		t.Fatal("not an exact rollback")
	}
	if got := read("list"); len(got["items"].([]any)) != 0 {
		t.Fatal(got)
	}
	if retry := create(restored); retry != pin {
		t.Fatal("same synthetic registration after rollback was not deterministic")
	}
	if demoCommand(t, "rollback", root, "--expect", pin, "--to", seed) != seed {
		t.Fatal("missing original generation")
	}
}

func TestStaticDemoOrdinaryInventory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "noust.db")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../../internal/state/testdata/snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", dir)
	before := demoImage(t, dir)
	var out, stderr bytes.Buffer
	// This is the established v18 CLI contract for ordinary copies, not
	// the correct presentation for a synthetic, undeployed registration.
	const want = `{"items":[{"detail":"live state unavailable in a snapshot","domain":"app.example.test","healthy":null,"port":9050,"ssl_enabled":true,"status":"Unknown","type":"python"},{"detail":"served directly by the web server","domain":"static.example.test","healthy":true,"port":null,"ssl_enabled":true,"status":"Static","type":"static"}]}`
	if got := run(context.Background(), []string{"list", "--json"}, &out, &stderr); got != 0 || out.String() != want+"\n" || stderr.Len() != 0 || demoImage(t, dir) != before {
		t.Fatalf("ordinary listing changed: %d %s %s", got, &out, &stderr)
	}
}
