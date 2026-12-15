// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package panel_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/panel"
)

func triggerView(t *testing.T, extra string) http.Handler {
	t.Helper()
	schema, err := os.ReadFile("../state/testdata/app_triggers.sql")
	if err != nil {
		t.Fatal(err)
	}
	return panel.New(snapshotWith(t, string(schema)+extra), nil)
}

func TestTriggerConfigurationOptIn(t *testing.T) {
	const app = "/api/apps/app.example.test/"
	const other = "/api/apps/static.example.test/"
	h := triggerView(t, "")
	for _, name := range []string{"source-options", "update-schedule"} {
		for _, q := range []string{"", "?other=1"} {
			response(t, h, app+name+q, 404)
		}
		for _, q := range []string{"?snapshot=0", "?snapshot=not-public", "?snapshot=", "?snapshot=1&snapshot=1", "?snapshot=%xx"} {
			response(t, h, app+name+q, 400)
		}
		body := response(t, h, app+name+"?snapshot=1", 200)
		if body["snapshot"] != true || body["editable"] != false || body["domain"] != "app.example.test" {
			t.Fatal(body)
		}
	}
	config := response(t, h, app+"source-options?snapshot=1", 200)
	if config["submodules"] != false || config["lfs"] != "on" || config["shallow"] != false || config["skip_markers"] != false || config["customised"] != true || config["watch_path_count"] != 2.0 || config["watch_paths"] != nil {
		t.Fatal(config)
	}
	def := response(t, h, other+"source-options?snapshot=1", 200)
	if def["customised"] != false || def["submodules"] != true || def["shallow"] != true || def["skip_markers"] != true || def["lfs"] != "auto" || def["watch_path_count"] != 0.0 || !reflect.DeepEqual(def["watch_paths"], []any{}) {
		t.Fatal(def)
	}
	saved := response(t, h, app+"update-schedule?snapshot=1", 200)
	if saved["scheduled"] != true || saved["calendar"] != "Sun *-*-* 03:00:00" || saved["enabled"] != false || saved["backup_first"] != true || saved["only_if_new"] != false || saved["last_run_at"] != "2026-11-02T03:00:00+00:00" || saved["last_outcome"] != "updated" || saved["last_deployment_id"] != 1.0 || saved["last_detail"] != nil || saved["next_run"] != nil {
		t.Fatal(saved)
	}
	absent := response(t, h, other+"update-schedule?snapshot=1", 200)
	if absent["scheduled"] != false || absent["calendar"] != nil || absent["enabled"] != true || absent["last_outcome"] != nil || len(absent["aliases"].(map[string]any)) != 4 {
		t.Fatal(absent)
	}
}

func TestTriggerHistory(t *testing.T) {
	const path = "/api/apps/APP.example.TEST/webhook/received"
	h := triggerView(t, "")
	body := response(t, h, path, 200)
	if body["domain"] != "app.example.test" || body["total"] != 2.0 {
		t.Fatal(body)
	}
	rows := body["items"].([]any)
	if len(rows) != 2 {
		t.Fatal(body)
	}
	rejected := rows[0].(map[string]any)
	if rejected["id"] != 2.0 || rejected["received_at"] != "2026-11-01T00:00:00+00:00" || rejected["outcome"] != "bad_signature" || rejected["count"] != 17.0 {
		t.Fatal(rejected)
	}
	push := rows[1].(map[string]any)
	if push["id"] != 1.0 || push["received_at"] != "2026-11-03T12:30:00.123456+05:30" || push["provider"] != "github" || push["event"] != "push" || push["outcome"] != "deploy_started" {
		t.Fatal(push)
	}
	for _, field := range []string{"detail", "job_id", "delivery_id", "branch"} {
		if v, ok := push[field]; !ok || v != nil {
			t.Fatal(push)
		}
	}
	for _, q := range []string{"?limit=1", "?limit=01.00", "?limit=bad&limit=1", "?limit=%2B1"} {
		page := response(t, h, path+q, 200)
		if page["total"] != 1.0 || !reflect.DeepEqual(page["items"], rows[:1]) {
			t.Fatal(page)
		}
	}
	for _, n := range []string{"", "not-public", "0", "-1", "101", "1.1", "9999999999999999999999"} {
		bad := response(t, h, path+"?limit="+n, 422)
		if bad["fields"].(map[string]any)["limit"] == nil || bad["error"] != "validation_error" {
			t.Fatal(bad)
		}
	}
	empty := response(t, triggerView(t, "DELETE FROM webhook_deliveries WHERE app_id=2"), path, 200)
	if empty["total"] != 0.0 || !reflect.DeepEqual(empty["items"], []any{}) {
		t.Fatal(empty)
	}
}

func TestTriggerBoundary(t *testing.T) {
	inner := triggerView(t, "")
	partial := panel.New(snapshot(t), nil)
	token, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "token")
	if err = os.WriteFile(file, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(file, inner)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"source-options?snapshot=1", "update-schedule?snapshot=1", "webhook/received"} {
		response(t, inner, "/api/apps/missing.example.test/"+suffix, 404)
		response(t, inner, "/api/apps/invalid:80/"+suffix, 400)
		response(t, partial, "/api/apps/app.example.test/"+suffix, 503)
		response(t, partial, "/api/apps/missing.example.test/"+suffix, 404)
		for _, method := range []string{"PUT", "DELETE", "POST", "PATCH", "HEAD"} {
			if got := request(t, inner, method, "/api/apps/app.example.test/"+suffix, 405).Header().Get("Allow"); got != "GET" {
				t.Fatal(got)
			}
		}
		var first []byte
		for _, prefix := range []string{"/api", "/api/v1"} {
			path := prefix + "/apps/app.example.test/" + suffix
			r := httptest.NewRequest("GET", "http://127.0.0.1:8080"+path, nil)
			r.RemoteAddr = "127.0.0.1:3210"
			denied := httptest.NewRecorder()
			h.ServeHTTP(denied, r)
			if denied.Code != 401 || denied.Header().Get("X-Noust-App-Trigger-Source") != "" {
				t.Fatal(denied.Code)
			}
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Header().Get("X-Noust-API-Version") != "1" || w.Header().Get("X-Noust-App-Trigger-Source") != "snapshot" || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), token) {
				t.Fatalf("%s: %d", path, w.Code)
			}
			if first != nil && !bytes.Equal(first, w.Body.Bytes()) {
				t.Fatal("alias mismatch")
			}
			first = w.Body.Bytes()
			for _, method := range []string{"PUT", "DELETE", "POST", "PATCH", "HEAD"} {
				r.Method = method
				blocked := httptest.NewRecorder()
				h.ServeHTTP(blocked, r)
				if blocked.Code != 405 || blocked.Header().Get("X-Noust-App-Trigger-Source") != "" {
					t.Fatalf("%s %s: %d", method, path, blocked.Code)
				}
			}
		}
	}
	for _, suffix := range []string{"webhook", "webhook-secret", "webhook/reveal", "webhook/registry", "source", "source-options/extra", "update-schedule/extra"} {
		response(t, inner, "/api/apps/app.example.test/"+suffix+"?snapshot=1", 404)
	}
}
