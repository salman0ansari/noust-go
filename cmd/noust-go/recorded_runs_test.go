// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRecordedAppRunsOnLoopback(t *testing.T) {
	withViewerOnLoopback(t, checkRecordedAppRuns)
}

func checkRecordedAppRuns(t *testing.T, send func(string, string, bool, int) []byte) {
	t.Helper()
	var session struct {
		Permissions []string `json:"permissions"`
	}
	if json.Unmarshal(send("GET", "/api/auth/session", true, 200), &session) != nil ||
		!reflect.DeepEqual(session.Permissions, []string{"apps.read", "self", "teams.read"}) {
		t.Fatal("viewer gained container or host permissions")
	}
	for _, api := range []string{"/api", "/api/v1"} {
		base := api + "/apps/"
		for name, via := range map[string]string{"app": "", "static": "", "stack": "compose", "build": "dockerfile", "oldbuild": "dockerfile", "rail": "railpack", "image": "image"} {
			domain := name + ".example.test"
			path := base + domain + "/runs"
			send("GET", path, false, 401)
			body := send("GET", path, true, 200)
			expected := map[string]any{"domain": domain, "form": "server", "via": nil, "image": nil}
			if via != "" {
				expected["form"] = "container"
				expected["via"] = via
			}
			var got map[string]any
			if json.Unmarshal(body, &got) != nil || !reflect.DeepEqual(got, expected) {
				t.Fatalf("%s unexpected overview projection", path)
			}
		}
		for name, code := range map[string]int{"absent": 404, "adopted": 400, "unknown": 400, "legacy": 503, "crossed": 503} {
			path := base + name + ".example.test/runs"
			send("GET", path, false, 401)
			send("GET", path, true, code)
		}
		app := base + "image.example.test"
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			send(method, app+"/runs", false, 401)
			send(method, app+"/runs", true, 405)
		}
		for _, suffix := range []string{"/runs/image", "/container", "/container/logs"} {
			send("GET", app+suffix, true, 404)
		}
	}
}
