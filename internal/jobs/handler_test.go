// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package jobs

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/state"
)

// Only test setup opens a writable handle. Use the real viewer gate and
// a fresh local credential, without listening on a socket or starting jobs.
func snapshot(t *testing.T, withJobs bool, edit string) *state.Store {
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
	fixtures := []string{"../state/testdata/snapshot.sql"}
	if withJobs {
		fixtures = append(fixtures, "testdata/jobs.sql")
	}
	for _, file := range fixtures {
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
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type viewer struct {
	http.Handler
	token string
}

func newViewer(t *testing.T, db *state.Store) viewer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "viewer")
	token, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(path, Wrap(db, http.NotFoundHandler()))
	if err != nil {
		t.Fatal(err)
	}
	return viewer{h, token}
}

func (v viewer) request(t *testing.T, method, path string, auth bool, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader("private-body"))
	r.RemoteAddr = "127.0.0.1:21212"
	if auth {
		r.Header.Set("Authorization", "Bearer "+v.token)
	}
	w := httptest.NewRecorder()
	v.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Noust-API-Version") != "1" {
		t.Fatal("missing gate response headers")
	}
	for _, secret := range []string{v.token, "private-body", "private-marker"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("a private value appeared in a job response")
		}
	}
	return w
}

func (v viewer) get(t *testing.T, path string, status int) []byte {
	t.Helper()
	w := v.request(t, "GET", path, true, status)
	if w.Header().Get("X-Noust-Job-Source") != "snapshot" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal("source or content type missing")
	}
	if status >= 400 {
		var problem map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil || problem["error"] == nil || problem["detail"] == nil {
			t.Fatal("expected error contract")
		}
	}
	return w.Body.Bytes()
}

func TestJobViewerGateAndFallback(t *testing.T) {
	v := newViewer(t, snapshot(t, true, ""))
	for _, prefix := range []string{"/api", "/api/v1"} {
		for _, route := range []string{"/jobs", "/jobs/active", "/jobs/f00d", "/operations/active"} {
			w := v.request(t, "GET", prefix+route, false, 401)
			if w.Header().Get("X-Noust-Job-Source") != "" {
				t.Fatal("jobs middleware ran before authentication")
			}
		}
		v.get(t, prefix+"/jobs", 200)
		v.get(t, prefix+"/jobs/active", 200)
		v.get(t, prefix+"/jobs/f00d", 200)
		v.get(t, prefix+"/operations/active", 501)
		v.request(t, "POST", prefix+"/jobs/f00d/cancel", true, 405)
		v.request(t, "DELETE", prefix+"/jobs/cleanup", true, 405)
	}
	for _, path := range []string{"/api/jobs/f00d/log", "/api/jobs/f00d/cancel", "/api/jobs/queue", "/api/jobs/cleanup", "/api/jobs/update", "/api/jobs/", "/api/jobs-extra", "/api/apps", "/api/operations/other"} {
		w := v.request(t, "GET", path, true, 404)
		if w.Header().Get("X-Noust-Job-Source") != "" {
			t.Fatalf("wrapped an unrelated route: %s", path)
		}
	}
	w := httptest.NewRecorder()
	Wrap(nil, http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("POST", "/api/jobs", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatal("inner handler should reject writes too")
	}
}

func TestJobListAndDetail(t *testing.T) {
	v := newViewer(t, snapshot(t, true, ""))
	for _, tc := range []struct{ path, ids string }{
		{"", "c3 b2 f00d a1 deadcafe"},
		{"?limit=1", "c3"},
		{"?status=completed", "deadcafe"},
		{"?domain=app.example.test", "b2 f00d"},
		{"?domain=removed.example.test&limit=1", "deadcafe"},
		{"?status=failed&status=pending&limit=0&limit=100", "a1"},
		{"?domain=app.example.test&status=failed", "b2"},
		{"?domain=unknown.example.test", ""},
		{"?status=&domain=", "c3 b2 f00d a1 deadcafe"},
		{"/active", "f00d a1"},
	} {
		var list JobListResponse
		if err := json.Unmarshal(v.get(t, "/api/jobs"+tc.path, 200), &list); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, job := range list.Jobs {
			ids = append(ids, job.ID)
		}
		if list.Jobs == nil || list.Total != len(ids) || list.Active != 2 || strings.Join(ids, " ") != tc.ids {
			t.Fatalf("wrong list for %q: %v, total %d active %d", tc.path, ids, list.Total, list.Active)
		}
	}
	for id, stateName := range map[string]string{"f00d": "running", "a1": "queued", "deadcafe": "succeeded", "b2": "failed", "c3": "cancelled"} {
		raw := v.get(t, "/api/jobs/"+id, 200)
		var job map[string]any
		if err := json.Unmarshal(raw, &job); err != nil {
			t.Fatal(err)
		}
		if len(job) != 27 || job["id"] != id || job["state"] != stateName || job["description"] != "" ||
			job["cancellable"] != false || job["cancel_requested"] != false || !reflect.DeepEqual(job["logs"], []any{}) {
			t.Fatalf("wire fields for %s: count %d", id, len(job))
		}
		for _, key := range []string{"actor", "queue_position", "waiting_for", "error", "error_output", "error_coded", "cancel_blocked_reason", "current_step_coded"} {
			if value, exists := job[key]; !exists || value != nil {
				t.Fatalf("expected explicit null for %s", key)
			}
		}
		if id == "deadcafe" {
			if job["deployment_id"] != float64(17) || !reflect.DeepEqual(job["result"], map[string]any{"deployment_id": float64(17)}) ||
				job["name"] != "Deploy removed.example.test" || !reflect.DeepEqual(job["metadata"], map[string]any{"domain": "removed.example.test"}) {
				t.Fatal("did not preserve the safe deployment link")
			}
		} else if job["result"] != nil || job["deployment_id"] != nil {
			t.Fatal("unexpected job result")
		}
		if id == "a1" && !reflect.DeepEqual(job["metadata"], map[string]any{}) {
			t.Fatal("server job should have no domain")
		}
		if (stateName == "running" || stateName == "queued") != strings.Contains(fmt.Sprint(job["current_step"]), "Snapshot only") {
			t.Fatal("ambiguous snapshot progress")
		}
	}
}

func TestJobValidationAndMissingState(t *testing.T) {
	v := newViewer(t, snapshot(t, true, ""))
	for _, suffix := range []string{"?limit=0", "?limit=101", "?limit=", "?limit=private-marker"} {
		if !strings.Contains(string(v.get(t, "/api/jobs"+suffix, 422)), `"fields":{"limit":`) {
			t.Fatal("missing field error")
		}
	}
	for _, suffix := range []string{"?status=queued", "?status=private-marker", "?domain=%zz", "/private-marker", "/DEADCAFE"} {
		v.get(t, "/api/jobs"+suffix, 400)
	}
	v.get(t, "/api/jobs/eeee", 404)
	for _, db := range []*state.Store{nil, snapshot(t, false, ""), snapshot(t, true, "UPDATE jobs SET progress='private-marker' WHERE id='a1'")} {
		v := newViewer(t, db)
		for _, route := range []string{"/api/jobs", "/api/jobs/active", "/api/jobs/a1"} {
			v.get(t, route, 503)
		}
	}
	empty := newViewer(t, snapshot(t, true, "DELETE FROM jobs"))
	for _, route := range []string{"/api/jobs", "/api/jobs/active"} {
		if strings.TrimSpace(string(empty.get(t, route, 200))) != `{"jobs":[],"total":0,"active":0}` {
			t.Fatal("empty, present jobs table should be distinguishable from unavailable history")
		}
	}
}

func TestJobCatalog(t *testing.T) {
	if len(titles) != 35 {
		t.Fatal("expected all 35 JobType values from Noust 4.3")
	}
	for kind := range titles {
		for _, domain := range []string{"", "app.example.test"} {
			name, coded := title(kind, domain)
			if name == "" || strings.Contains(name, "{") || !strings.HasPrefix(coded.Code, "jobs.title.") || coded.Params == nil {
				t.Fatalf("incomplete title for %s", kind)
			}
		}
	}
	for _, tc := range []struct{ kind, domain, code string }{
		{"cert_create", "acme", "cert_acme_account"},
		{"cert_renew", "all", "cert_renew_all"},
		{"backup", "", "backup_any"},
		{"app_exec", "app.example.test", "app_exec"},
		{"private-marker", "app.example.test", "custom_of_app"},
	} {
		out := response(state.JobRecord{Type: tc.kind, Domain: tc.domain})
		if out.Title.Code != "jobs.title."+tc.code || strings.Contains(out.Type, "private-marker") {
			t.Fatalf("unexpected title for %s", tc.kind)
		}
	}
}
