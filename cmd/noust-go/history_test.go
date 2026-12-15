// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func assertHistoryHeaders(t *testing.T, path string, status int, h http.Header) {
	t.Helper()
	key, value := "", ""
	switch {
	case strings.Contains(path, "/system/changelog"), strings.Contains(path, "/system/release-notes"):
		key, value = "X-Noust-Notes-Source", "bundled-upstream"
	case strings.Contains(path, "/source-options"), strings.Contains(path, "/update-schedule"), strings.Contains(path, "/webhook/received"):
		key, value = "X-Noust-App-Trigger-Source", "snapshot"
	case strings.HasSuffix(path, "/runs") && strings.Contains(path, "/apps/"):
		key, value = "X-Noust-App-Runs-Source", "snapshot"
	case strings.Contains(path, "/notifications/deliveries"):
		key, value = "X-Noust-Notification-Source", "snapshot"
	default:
		return
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Fatal("history caching allowed")
	}
	if status == 200 && h.Get(key) != value {
		t.Fatalf("%s missing provenance %s", path, key)
	}
	if status == 401 && h.Get(key) != "" {
		t.Fatal("history reached before authentication")
	}
}

func checkOperatorHistory(t *testing.T, send func(string, string, bool, int) []byte) {
	t.Helper()
	session := send("GET", "/api/auth/session", true, 200)
	for _, role := range []string{"settings.read", "server.read", "settings.write", "server.write"} {
		if bytes.Contains(session, []byte(role)) {
			t.Fatalf("viewer gained %s", role)
		}
	}
	for _, api := range []string{"/api", "/api/v1"} {
		changes := api + "/system/changelog"
		notes := api + "/system/release-notes"
		history := api + "/notifications/deliveries"
		var timeline struct {
			Current string            `json:"current_version"`
			Entries []json.RawMessage `json:"entries"`
		}
		body := send("GET", changes+"?limit=60", true, 200)
		if json.Unmarshal(body, &timeline) != nil || timeline.Current != "4.3.0" || len(timeline.Entries) != 40 {
			t.Fatal("upstream catalog mismatch")
		}
		var current struct {
			Available bool            `json:"available"`
			URL       string          `json:"url"`
			Entry     json.RawMessage `json:"entry"`
			Reason    string          `json:"reason"`
		}
		body = send("GET", notes+"?version=4.3.0", true, 200)
		if json.Unmarshal(body, &current) != nil || !current.Available || current.URL != "" || !bytes.Equal(current.Entry, timeline.Entries[0]) {
			t.Fatal("current release must come from the packaged catalog")
		}
		body = send("GET", notes+"?version=99.0.0", true, 200)
		if json.Unmarshal(body, &current) != nil || current.Available || current.URL != "" || string(current.Entry) != "null" || current.Reason == "" {
			t.Fatal("online update implied")
		}
		for _, path := range []string{notes, notes + "?version=latest", changes + "?limit=61", history + "?limit=0"} {
			send("GET", path, false, 401)
			send("GET", path, true, 422)
		}
		send("GET", history+"?state=absent", true, 400)
		send("GET", history+"?channel=PRIVATE", true, 400)
		var page struct {
			Snapshot bool             `json:"snapshot"`
			Items    []map[string]any `json:"items"`
			Counts   map[string]int   `json:"counts"`
		}
		body = send("GET", history+"?state=held&channel=ops_b&limit=1", true, 200)
		if json.Unmarshal(body, &page) != nil || !page.Snapshot || len(page.Items) != 1 || len(page.Counts) != 4 {
			t.Fatal("expected filtered recorded deliveries with global counts")
		}
		for _, state := range []string{"held", "failed", "sent", "retrying"} {
			if page.Counts[state] != 1 {
				t.Fatalf("bad total for %s", state)
			}
		}
		row := page.Items[0]
		if len(row) != 8 || row["id"] != float64(3) || row["state"] != "held" || row["held_for"] != "quiet" || row["can_retry"] != false || bytes.Contains(body, []byte("ops_b")) {
			t.Fatal("expected a non-retryable redacted held record")
		}
		for _, path := range []string{changes, notes, history, history + "/sweep", history + "/4/retry", api + "/notifications/channels", api + "/system/update"} {
			send("POST", path, false, 401)
			for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
				send(method, path, true, 405)
			}
		}
		for _, path := range []string{api + "/notifications/channels", history + "/sweep", history + "/4/retry", api + "/system/update"} {
			send("GET", path, true, 404)
		}
	}
}
