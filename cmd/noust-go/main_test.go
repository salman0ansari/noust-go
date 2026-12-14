// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/gate"
)

func fixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("NOUST_DATA_DIR", dir)
	if err := os.Mkdir(filepath.Join(dir, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(dir, "state", "noust.db")
	if err := os.WriteFile(filename, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filename)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"state/testdata/snapshot.sql", "cli/testdata/organization.sql", "jobs/testdata/jobs.sql",
		"notifications/testdata/deliveries.sql", "state/testdata/cron_history.sql", "state/testdata/domains.sql", "state/testdata/app_triggers.sql", "state/testdata/app_runs.sql",
	} {
		sqlBytes, err := os.ReadFile(filepath.Join("../../internal", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(sqlBytes)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE roles(name TEXT PRIMARY KEY,kind TEXT,permissions TEXT,edited INTEGER);
        INSERT INTO roles VALUES('owner','protected','[]',0),('viewer','seeded','[]',0),
        ('limited','custom','["apps.read","PRIVATE","apps.read"]',1);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run(context.Background(), []string{"web", "token", "--new"}, &out, io.Discard); code != 0 {
		t.Fatal(code)
	}
	token := strings.TrimSpace(out.String())
	file := filepath.Join(dir, "viewer")
	if err := os.WriteFile(file, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return file, token
}

func TestCommandBoundary(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "relative")
	for _, tc := range []struct {
		args string
		code int
	}{
		{"--version", 0}, {"--help", 0}, {"web start --help", 0}, {"status --help", 0}, {"release --help", 0},
		{"snapshot --help", 0}, {"snapshot status", 2}, {"snapshot edit --root relative", 2},
		{"domain list --help", 0}, {"domain list", 2}, {"domain check app.example.test", 2},
		{"domain add PRIVATE", 2}, {"domain list app.example.test --refresh", 2},
		{"cron history --help", 0}, {"cron history", 1}, {"cron history --limit 501", 2},
		{"cron history PRIVATE", 2}, {"cron run PRIVATE", 2}, {"cron history --output", 2},
		{"app tag add site.example.test new", 2}, {"team rename default New", 2},
		{"list", 1}, {"unknown", 2}, {"web enable", 2}, {"web start --insecure-http", 2},
		{"web start --host 0.0.0.0 --token-file /none", 2}, {"web start --token-file /none --port 65536", 2},
		{"web start --token-file /none --port 0", 2},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), strings.Fields(tc.args), &stdout, &stderr); code != tc.code {
			t.Errorf("%s: exit %d, stderr %s", tc.args, code, stderr.String())
		}
	}
	fixture(t)
	for _, args := range []string{
		"list --json", "status app.example.test --json", "domain list app.example.test --json", "history --json", "team list --json",
		"project list --json", "environment list --json", "cron history --json", "--json cron history --limit=1",
	} {
		var out bytes.Buffer
		if c := run(context.Background(), strings.Fields(args), &out, io.Discard); c != 0 || !json.Valid(out.Bytes()) || strings.Contains(out.String(), "PRIVATE") {
			t.Errorf("%s: exit %d or unexpected JSON", args, c)
		}
	}
}

func TestPublishedOperationsOnLoopback(t *testing.T) {
	withViewerOnLoopback(t, checkPublishedOperations)
}

// Give every independent contract suite its own immutable fixture,
// viewer and listener. Never raise the gate's live request budgets.
func withViewerOnLoopback(t *testing.T, check func(*testing.T, func(string, string, bool, int) []byte)) {
	t.Helper()
	file, token := fixture(t)
	database := filepath.Join(os.Getenv("NOUST_DATA_DIR"), "state", "noust.db")
	before, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		after, err := os.ReadFile(database)
		if err != nil || !bytes.Equal(before, after) {
			t.Error("viewer changed snapshot")
		}
		children, err := os.ReadDir(filepath.Dir(database))
		if err != nil || len(children) != 1 {
			t.Error("viewer left database sidecars")
		}
	}()
	db, err := snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err := viewer(db, file)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, l, h) }()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	defer func() {
		client.CloseIdleConnections()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	send := func(method, path string, auth bool, status int) []byte {
		t.Helper()
		body := ""
		if strings.HasSuffix(path, "/auth/login") {
			body = fmt.Sprintf(`{"token":%q}`, token)
		}
		req, err := http.NewRequest(method, "http://"+l.Addr().String()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		buf, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s: wanted %d, got %d", method, path, status, res.StatusCode)
		}
		if res.Header.Get("X-Noust-API-Version") != "1" || res.Header.Get("Content-Type") != "application/json" || !json.Valid(buf) {
			t.Fatalf("%s %s: invalid API headers or JSON", method, path)
		}
		assertHistoryHeaders(t, path, status, res.Header)
		for _, secret := range []string{token, "PRIVATE", "private-marker", "not-public"} {
			if bytes.Contains(buf, []byte(secret)) {
				t.Fatalf("sensitive field exposed in %s", path)
			}
		}
		return buf
	}
	check(t, send)
}

func checkPublishedOperations(t *testing.T, send func(string, string, bool, int) []byte) {
	t.Helper()
	var spec struct {
		Info  map[string]any                       `json:"info"`
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(send("GET", "/api/openapi.json", true, 200), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Info["version"] != "1" || spec.Info["x-noust-version"] != gate.Version {
		t.Fatal("incorrect API version")
	}
	replacements := strings.NewReplacer("{domain}", "app.example.test", "{team}", "demo", "{project}", "shop", "{deployment_id}", "2", "{job_id}", "deadcafe", "{sid_prefix}", "012345abcdef")
	checked := 0
	for templated, methods := range spec.Paths {
		for verb, op := range methods {
			method := strings.ToUpper(verb)
			security, explicit := op["security"].([]any)
			public := explicit && len(security) == 0
			issuedOnly := templated == "/api/auth/sessions/{sid_prefix}" && method == "DELETE" ||
				templated == "/api/auth/sessions/revoke-others" && method == "POST"
			for _, prefix := range []string{"/api", "/api/v1"} {
				path := prefix + strings.TrimPrefix(replacements.Replace(templated), "/api")
				if issuedOnly {
					// Positive cases need real issued sessions and CSRF, not
					// this metadata harness's raw viewer credential.
					send(method, path, false, 401)
					send(method, path, true, 400)
					continue
				}
				if op["x-noust-go-mode"] == "snapshot-opt-in" {
					send(method, path, false, 401)
					send(method, path, true, 404)
					send(method, path+"?snapshot=0", true, 400)
					send(method, path+"?snapshot=1&snapshot=1", true, 400)
					path += "?snapshot=1"
					for _, verb := range []string{"POST", "PUT", "PATCH", "DELETE"} {
						send(verb, path, false, 401)
						send(verb, path, true, 405)
					}
				}
				if templated == "/api/system/release-notes" {
					path += "?version=4.3.0"
				}
				if !public {
					send(method, path, false, 401)
				}
				send(method, path, !public, 200)
			}
			checked++
		}
	}
	if checked != 37 {
		t.Fatalf("expected 37 declared operations, got %d", checked)
	}
	checkOperatorHistory(t, send)
	// The restricted domain report is CLI-only, even with recorded rows.
	if _, declared := spec.Paths["/api/apps/{domain}/domains"]; declared {
		t.Fatal("CLI-only domain inventory advertised over HTTP")
	}
	for _, prefix := range []string{"/api", "/api/v1"} {
		domains := prefix + "/apps/app.example.test/domains"
		send("GET", domains, false, 401)
		send("GET", domains, true, 404)
		send("GET", domains+"/www.example.test/dns", true, 404)
		send("POST", domains, true, 405)
		send("PUT", domains+"/www.example.test/enabled", true, 405)
	}
	// The panel treats a successful cron/history GET as a full result
	// with captured output and rescheduling controls. A CLI-only report
	// must not advertise that live capability, even with ledger data.
	if _, declared := spec.Paths["/api/cron/history"]; declared {
		t.Fatal("CLI-only task history advertised over HTTP")
	}
	for _, prefix := range []string{"/api", "/api/v1"} {
		send("GET", prefix+"/cron/history", false, 401)
		send("GET", prefix+"/cron/history", true, 404)
		send("POST", prefix+"/cron/test/run", true, 405)
	}
	send("POST", "/api/jobs/update", true, 405)
	send("GET", "/api/operations/active", true, 501)
	send("GET", "/api/teams/missing/projects", true, 404)
	send("GET", "/api/teams/demo/projects/missing/environments", true, 404)
	send("GET", "/api/nonexistent", true, 404)
	send("GET", "/api/v1/v1/apps", true, 404)
	t.Logf("verified %d declared operations against both API prefixes", checked)
}
