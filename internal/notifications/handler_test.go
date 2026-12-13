// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package notifications

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/state"
)

const route = "/api/notifications/deliveries"

func fixture(t *testing.T, edit string) *state.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, file := range []string{"../state/testdata/snapshot.sql", "testdata/deliveries.sql"} {
		ddl, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			t.Fatal(err)
		}
	}
	if edit != "" {
		if _, err := db.Exec(edit); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// Use the actual gate in process. There is no network listener or sender.
func viewer(t *testing.T, db *state.Store) func(string, string, bool, int) *httptest.ResponseRecorder {
	t.Helper()
	file := filepath.Join(t.TempDir(), "viewer")
	token, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(file, Wrap(db, http.NotFoundHandler()))
	if err != nil {
		t.Fatal(err)
	}
	return func(method, path string, auth bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d, want %d", method, path, w.Code, status)
		}
		for _, secret := range []string{"PRIVATE", "ops-a", "ops_b", token} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("private field or filter echoed")
			}
		}
		return w
	}
}

func TestRecordedHistory(t *testing.T) {
	request := viewer(t, fixture(t, ""))
	for _, tc := range []struct {
		query string
		ids   []int64
	}{
		{"", []int64{4, 3, 2, 1}},
		{"?state=failed", []int64{2}},
		{"?channel=ops_b", []int64{3, 2}},
		{"?state=held&channel=ops_b", []int64{3}},
		{"?state=failed&channel=ops-a", []int64{}},
		{"?limit=0&limit=1&channel=ops_b&channel=ops-a&state=sent&state=retrying", []int64{4}},
		{"?limit=500&channel=" + strings.Repeat("a", 32), []int64{}},
	} {
		w := request("GET", route+tc.query, true, 200)
		if w.Header().Get("X-Noust-Notification-Source") != "snapshot" || w.Header().Get("Content-Type") != "application/json" {
			t.Fatal("missing snapshot response headers")
		}
		var got HistoryResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !got.Snapshot || got.Counts != (state.DeliveryCounts{Retrying: 1, Held: 1, Sent: 1, Failed: 1}) || got.Items == nil {
			t.Fatal("wrong snapshot label or totals")
		}
		ids := make([]int64, len(got.Items))
		for i, d := range got.Items {
			ids[i] = d.ID
			if d.CanRetry {
				t.Fatal("snapshot must never offer retries")
			}
			if d.ID == 4 && (d.Attempts != 2 || d.State != "retrying" || d.CreatedAt != 103 || d.UpdatedAt != 106.75 || d.NextAttemptAt == nil || *d.NextAttemptAt != 160.5) {
				t.Fatal("retry history mismatch")
			}
			if d.ID == 3 && (d.HeldFor == nil || *d.HeldFor != "quiet") {
				t.Fatal("hold reason missing")
			}
		}
		if !slices.Equal(ids, tc.ids) {
			t.Fatalf("unexpected recorded IDs: %v", ids)
		}
	}
	var body struct {
		Items []map[string]any `json:"items"`
	}
	w := request("GET", route, true, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	keys := []string{"id", "state", "attempts", "created_at", "updated_at", "next_attempt_at", "held_for", "can_retry"}
	for _, row := range body.Items {
		if len(row) != len(keys) || row["can_retry"] != false {
			t.Fatal("unexpected field or retry capability")
		}
		for _, key := range keys {
			if _, ok := row[key]; !ok {
				t.Fatalf("missing %s", key)
			}
		}
	}
}

func TestRecordedHistoryGateAndValidation(t *testing.T) {
	request := viewer(t, fixture(t, ""))
	for _, path := range []string{route, "/api/v1/notifications/deliveries"} {
		if request("GET", path, false, 401).Header().Get("X-Noust-Notification-Source") != "" {
			t.Fatal("adapter reached before authentication")
		}
		request("GET", path, true, 200)
		request("POST", path, true, 405)
		for _, suffix := range []string{"/sweep", "/1/retry"} {
			request("POST", path+suffix, true, 405)
			request("GET", path+suffix, true, 404)
		}
	}
	for _, q := range []string{"state=", "state=Sent", "state=PRIVATE", "channel=", "channel=PRIVATE", "channel=a%40example.test",
		"channel=" + strings.Repeat("a", 33), "channel=ops-a%0A", "channel=%zz", "channel=1", "state=held%20"} {
		request("GET", route+"?"+q, true, 400)
	}
	for _, q := range []string{"limit=", "limit=0", "limit=501", "limit=PRIVATE", "state=PRIVATE&limit=-1"} {
		if !strings.Contains(request("GET", route+"?"+q, true, 422).Body.String(), `"fields":{"limit":`) {
			t.Fatal("no limit validation")
		}
	}
	for _, db := range []*state.Store{nil, fixture(t, "DROP TABLE notification_deliveries"), fixture(t, "UPDATE notification_deliveries SET held_for='PRIVATE' WHERE id=1")} {
		v := viewer(t, db)
		w := v("GET", route, true, 503)
		if !strings.Contains(w.Body.String(), `"error":"internal"`) || strings.Contains(w.Body.String(), `"items"`) {
			t.Fatal("invalid history must return a stable error only")
		}
	}
	w := httptest.NewRecorder()
	Wrap(nil, http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("POST", route, nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatal("adapter accepted mutation")
	}
}
