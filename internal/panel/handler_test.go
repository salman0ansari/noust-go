// SPDX-License-Identifier: AGPL-3.0-or-later

package panel_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	noustgo "github.com/salman0ansari/noust-go"
	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/panel"
	"github.com/salman0ansari/noust-go/internal/state"
)

// These tests exercise the inner renderer against temporary, synthetic v18
// state. Nothing listens on the network; the outer gate has separate tests.
func snapshot(t *testing.T) *state.Store {
	t.Helper()
	return snapshotWith(t, "")
}

func snapshotWith(t *testing.T, extra string) *state.Store {
	t.Helper()
	schema, err := os.ReadFile("../state/testdata/snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(string(schema) + `
		UPDATE apps SET env_vars='not-public', webhook_secret='not-public' WHERE id=2;
		UPDATE services SET command='not-public', environment='not-public';
		UPDATE deployments SET error='not-public', certificate_output='not-public' WHERE id=2;
	` + extra)
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func request(t *testing.T, h http.Handler, method, path string, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	if w.Code != status {
		t.Fatalf("%s %s: expected %d, got %d: %.240s", method, path, status, w.Code, w.Body.String())
	}
	return w
}

func response(t *testing.T, h http.Handler, path string, status int) map[string]any {
	t.Helper()
	w := request(t, h, "GET", path, status)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: unexpected headers %v", path, w.Header())
	}
	if strings.Contains(w.Body.String(), "not-public") {
		t.Fatalf("%s leaked private state", path)
	}
	return body
}

func TestAppInventory(t *testing.T) {
	h := panel.New(snapshot(t), noustgo.Assets())
	list := response(t, h, "/api/apps", 200)
	if list["total"] != 2.0 || len(list["apps"].([]any)) != 2 {
		t.Fatal(list)
	}
	detail := response(t, h, "/api/apps/APP.Example.Test", 200)
	if detail["domain"] != "app.example.test" || detail["status"] != "unknown" ||
		detail["webhook_enabled"] != true || detail["start_command"] != nil {
		t.Fatal(detail)
	}
	filter := "/api/apps?team=+Demo&project=SHOP&environment=Production&tag=green&tag=+LIVE+"
	wanted := response(t, h, filter, 200)
	if wanted["total"] != 1.0 || !reflect.DeepEqual(wanted["apps"], []any{detail}) {
		t.Fatal(wanted)
	}
	for _, filter := range []string{"team=", "environment=missing", "project=other", "tag=other"} {
		got := response(t, h, "/api/apps?"+filter, 200)
		if got["total"] != 0.0 || !reflect.DeepEqual(got["apps"], []any{}) {
			t.Fatal(got)
		}
	}
	site := response(t, h, "/api/apps/static.example.test", 200)
	if site["status"] != "static" || !reflect.DeepEqual(site["tags"], []any{}) {
		t.Fatal(site)
	}
	groups := response(t, h, "/api/tags", 200)
	if !reflect.DeepEqual(groups["tags"], []any{
		map[string]any{"tag": "live", "applications": []any{"app.example.test"}},
		map[string]any{"tag": "web", "applications": []any{"app.example.test"}},
	}) || groups["total"] != 2.0 {
		t.Fatal(groups)
	}
	tags := response(t, h, "/api/apps/app.example.test/tags", 200)
	if !reflect.DeepEqual(tags["tags"], []any{"live", "web"}) || tags["max_tags"] != 16.0 {
		t.Fatal(tags)
	}
}

func TestTagAndWebhookProjection(t *testing.T) {
	const app = "/api/apps/STATIC.Example.Test"
	h := panel.New(snapshotWith(t, "UPDATE apps SET port='invalid' WHERE id=1; DELETE FROM app_tags"), nil)
	response(t, h, "/api/apps", 503)
	response(t, h, app, 503)
	if got := response(t, h, "/api/tags", 200); !reflect.DeepEqual(got, map[string]any{"tags": []any{}, "total": 0.0}) {
		t.Fatal(got)
	}
	if got := response(t, h, app+"/tags", 200); !reflect.DeepEqual(got, map[string]any{
		"tags": []any{}, "domain": "static.example.test", "max_tags": 16.0,
	}) {
		t.Fatal(got)
	}
	history := response(t, h, app+"/webhook/deliveries", 200)
	if history["total"] != 1.0 || history["items"].([]any)[0].(map[string]any)["deployment_id"] != 2.0 {
		t.Fatal(history)
	}
	bad := panel.New(snapshotWith(t, "INSERT INTO app_tags VALUES (1, x'ff')"), nil)
	for _, path := range []string{"/api/tags", app + "/tags", app + "/webhook/deliveries"} {
		response(t, bad, path, 503)
	}
}

func TestDeploymentHistory(t *testing.T) {
	h := panel.New(snapshot(t), noustgo.Assets())
	first := response(t, h, "/api/deployments?limit=2", 200)
	firstRows := first["items"].([]any)
	if len(firstRows) != 2 || first["total"] != 3.0 || first["next_before_id"] != 2.0 {
		t.Fatal(first)
	}
	second := response(t, h, "/api/deployments?limit=2&before_id=2", 200)
	secondRows := second["items"].([]any)
	if len(secondRows) != 1 || second["total"] != 3.0 || second["next_before_id"] != nil {
		t.Fatal(second)
	}
	for i, row := range append(firstRows, secondRows...) {
		got := response(t, h, "/api/deployments/"+strconv.Itoa(3-i), 200)
		if !reflect.DeepEqual(got, row) || got["rollback_available"] != false {
			t.Fatal(got)
		}
	}
	filtered := response(t, h, "/api/deployments?domain=STATIC.example.test&status=success&trigger=webhook&limit=200", 200)
	if filtered["total"] != 1.0 || !reflect.DeepEqual(filtered["items"], []any{firstRows[1]}) {
		t.Fatal(filtered)
	}
	history := response(t, h, "/api/apps/static.example.test/webhook/deliveries", 200)
	if !reflect.DeepEqual(history["items"], []any{map[string]any{
		"deployment_id": 2.0, "status": "success", "started_at": "2026-01-02T00:00:00+00:00", "git_commit": nil, "error": nil,
	}}) || history["total"] != 1.0 {
		t.Fatal(history)
	}
	empty := response(t, h, "/api/apps/app.example.test/webhook/deliveries", 200)
	if !reflect.DeepEqual(empty["items"], []any{}) || empty["total"] != 0.0 {
		t.Fatal(empty)
	}
}

func TestAPIRefusals(t *testing.T) {
	h := panel.New(snapshot(t), noustgo.Assets())
	for _, test := range []struct {
		path   string
		status int
		code   string
	}{
		{"/api/apps/missing.test", 404, "not_found"},
		{"/api/apps/missing.test/tags", 404, "not_found"},
		{"/api/apps/missing.test/webhook/deliveries", 404, "not_found"},
		{"/api/apps/not..valid", 400, "domainerror"},
		{"/api/apps?tag=bad%2Ftag", 400, "validationerror"},
		{"/api/apps?tag=", 400, "validationerror"},
		{"/api/apps?tag=%zz", 400, "validation_error"},
		{"/api/deployments?domain=https%3A%2F%2Fexample.test", 400, "domainerror"},
		{"/api/deployments?limit=0", 422, "validation_error"},
		{"/api/deployments?limit=201", 422, "validation_error"},
		{"/api/deployments?limit=", 422, "validation_error"},
		{"/api/deployments?before_id=huge", 422, "validation_error"},
		{"/api/deployments?status=", 422, "validation_error"},
		{"/api/deployments?trigger=unknown", 422, "validation_error"},
		{"/api/deployments/not-an-id", 422, "validation_error"},
		{"/api/deployments/999", 404, "not_found"},
	} {
		got := response(t, h, test.path, test.status)
		if got["error"] != test.code || got["detail"] == "" || got["output"] != nil {
			t.Errorf("%s: %v", test.path, got)
		}
	}
	multi := response(t, h, "/api/deployments?limit=-2&trigger=bad&status=bad&before_id=oops", 422)
	if len(multi["fields"].(map[string]any)) != 4 {
		t.Fatal(multi)
	}
	notFound := response(t, h, "/api/deployments/999", 404)
	if notFound["coded"].(map[string]any)["code"] != "deployments_api.not_found" {
		t.Fatal(notFound)
	}
}

func TestMachinePathsNeverServeHTML(t *testing.T) {
	h := panel.New(nil, noustgo.Assets())
	for _, path := range []string{"/api", "/api/missing", "/api/apps/native-sites", "/api/apps/static.test/files",
		"/api/apps/static.test/env", "/api/deployments/1/log", "/events", "/hooks/x", "/ws/terminal", "/health/x",
		"/assets", "/assets/", "/assets/missing.js", "/assets/index.html", "/assets/.hidden.js", "/assets/foo/a.js"} {
		response(t, h, path, 404)
	}
	for _, path := range []string{"/.", "/./", "/..", "/assets/%2e%2e/test.js", "/a//b", "/a%5Cb", "/a%2Fb", "/a%00b"} {
		response(t, h, path, 400)
	}
	for _, method := range []string{"POST", "PATCH", "DELETE", "PUT", "HEAD"} {
		request(t, h, method, "/api/apps", 405)
	}
	got := response(t, h, "/health", 200)
	if !reflect.DeepEqual(got, map[string]any{"status": "healthy", "service": "noust-web"}) {
		t.Fatal(got)
	}
	response(t, h, "/api/apps", 503)
	response(t, panel.New(nil, nil), "/", 503)
}

func TestCatalog(t *testing.T) {
	got := response(t, panel.New(nil, nil), "/api/apps/types", 200)
	types := got["types"].([]any)
	if len(types) != 22 || types[len(types)-1].(map[string]any)["type"] != "auto" {
		t.Fatal(types)
	}
	for _, item := range types {
		record := item.(map[string]any)
		if len(record) != 3 || record["name"] == "" || record["type"] == "" || record["default_port"].(float64) <= 0 {
			t.Fatal(record)
		}
	}
}

func TestRealConsoleAssets(t *testing.T) {
	assets := noustgo.Assets()
	h := panel.New(nil, assets)
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/apps", "/apps/example.test/deployments/2", "/apis", "/healthcheck", "/login?next=apps"} {
		get := request(t, h, "GET", path, 200)
		head := request(t, h, "HEAD", path, 200)
		if !bytes.Equal(get.Body.Bytes(), index) || head.Body.Len() != 0 ||
			!reflect.DeepEqual(get.Header(), head.Header()) || get.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(get.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %v", path, get.Header())
		}
	}
	err = fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		expected, err := fs.ReadFile(assets, name)
		if err != nil {
			return err
		}
		got := request(t, h, "GET", "/"+name, 200)
		if !bytes.Equal(got.Body.Bytes(), expected) {
			t.Fatalf("%s did not serve build bytes", name)
		}
		wantCache := "no-store"
		if strings.HasPrefix(name, "assets/") {
			wantCache = "public, max-age=31536000, immutable"
		}
		if got.Header().Get("Cache-Control") != wantCache || got.Header().Get("Content-Type") == "" {
			t.Errorf("%s: %v", name, got.Header())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Exercise the same mount order as the CLI: every collection and detail
// route must be private, both before and after canonicalizing /api/v1.
func TestViewerBoundary(t *testing.T) {
	token, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "viewer")
	if err = os.WriteFile(tokenFile, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(tokenFile, panel.New(snapshot(t), noustgo.Assets()))
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/apps", "/apps/types", "/apps/app.example.test", "/apps/app.example.test/tags",
		"/apps/static.example.test/webhook/deliveries", "/tags", "/deployments?limit=2", "/deployments/2"} {
		var first []byte
		for _, prefix := range []string{"/api", "/api/v1"} {
			r := httptest.NewRequest("GET", "http://127.0.0.1:8080"+prefix+route, nil)
			r.RemoteAddr = "127.0.0.1:3210"
			denied := httptest.NewRecorder()
			h.ServeHTTP(denied, r)
			if denied.Code != 401 || denied.Header().Get("X-Noust-API-Version") != "1" {
				t.Fatalf("anonymous %s%s: %d", prefix, route, denied.Code)
			}
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Header().Get("X-Noust-API-Version") != "1" ||
				w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), token) {
				t.Fatalf("signed in %s%s: %d", prefix, route, w.Code)
			}
			if first != nil && !bytes.Equal(first, w.Body.Bytes()) {
				t.Fatalf("%s alias mismatch", route)
			}
			first = w.Body.Bytes()
		}
	}
}
