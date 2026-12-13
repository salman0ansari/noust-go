// SPDX-License-Identifier: AGPL-3.0-or-later

package panel_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/panel"
	"github.com/salman0ansari/noust-go/internal/state"
)

type runsCase struct {
	Domain        string         `json:"domain"`
	AppType       string         `json:"app_type"`
	Method        *string        `json:"method"`
	Status        int            `json:"status"`
	Response      map[string]any `json:"response"`
	ImageWithheld bool           `json:"image_withheld"`
}

func readRunsFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Use the full fresh v18 structure. Write synthetic inputs once and close
// the setup handle before asking the real viewer to open an immutable copy.
func runsCopy(t *testing.T, cases []runsCase) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY;")
	exec(string(readRunsFile(t, "../freshschema/fixture.sql")))
	exec("INSERT INTO schema_version(version) VALUES (18)")
	for i, c := range cases {
		exec(`INSERT INTO apps(id,domain,app_type,is_static,app_path,env_vars,project_id,environment_id)
			VALUES(?,?,?,?,'private-path','not-public',1,1)`, i+1, c.Domain, c.AppType, c.AppType == "static")
		if c.Method != nil {
			var image any
			if *c.Method == "image" {
				image = "registry.example.test/team/demo:v1"
			}
			exec(`INSERT INTO app_container(app_id,method,image,registry_secret,updated_at)
				VALUES(?, ?, ?, 'not-public', '2026-01-02T03:04:05+00:00')`, i+1, *c.Method, image)
			if *c.Method == "railpack" {
				exec(`INSERT INTO releases(app_id,id,created_at,status,path)
					VALUES(?,'20260102-030405-nogit','2026-01-02T03:04:05+00:00','active','private-path')`, i+1)
			}
		}
	}
	exec(`INSERT INTO apps(domain,app_type,app_path) VALUES('orphan.example.test','static','')`)
	return path
}

func TestAppRunsPythonAndBoundary(t *testing.T) {
	var reference struct {
		Source string     `json:"source"`
		Cases  []runsCase `json:"cases"`
	}
	if err := json.Unmarshal(readRunsFile(t, "testdata/app_runs.json"), &reference); err != nil ||
		reference.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(reference.Cases) != 9 {
		t.Fatal("unexpected Python reference")
	}
	path := runsCopy(t, reference.Cases)
	before := sha256.Sum256(readRunsFile(t, path))
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	cred := filepath.Join(t.TempDir(), "viewer")
	if err := os.WriteFile(cred, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(cred, panel.New(s, nil))
	if err != nil {
		t.Fatal(err)
	}
	get := func(method, path string, auth bool, code int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
		r.RemoteAddr = "127.0.0.1:3210"
		if auth {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code || w.Header().Get("X-Noust-Api-Version") != "1" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: unexpected status or headers (%d)", path, w.Code)
		}
		source := w.Header().Get("X-Noust-App-Runs-Source")
		if (code == 200 && source != "snapshot") || (code != 200 && source != "") {
			t.Fatal("wrong source header")
		}
		for _, private := range []string{token, "private-path", "not-public", "registry.example.test/team", "20260102-030405-nogit"} {
			if bytes.Contains(w.Body.Bytes(), []byte(private)) {
				t.Fatal("exposed private value")
			}
		}
		return w.Body.Bytes()
	}
	for _, c := range reference.Cases {
		var canonical []byte
		for _, prefix := range []string{"/api", "/api/v1"} {
			path := prefix + "/apps/" + c.Domain + "/runs"
			get("GET", path, false, 401)
			body := get("GET", path, true, c.Status)
			if canonical != nil && !bytes.Equal(canonical, body) {
				t.Fatal("aliases differ")
			}
			canonical = body
			if c.Status == 200 {
				var got map[string]any
				if err := json.Unmarshal(body, &got); err != nil || !reflect.DeepEqual(got, c.Response) || len(got) != 4 || got["image"] != nil {
					t.Fatal("projected Python response differs", c.Domain)
				}
				if c.ImageWithheld != (got["via"] == "image" || got["via"] == "railpack") {
					t.Fatal("expected two deliberately reduced fixture responses")
				}
			}
		}
	}
	for _, prefix := range []string{"/api", "/api/v1"} {
		path := prefix + "/apps/NATIVE.example.test/runs"
		for _, method := range []string{"POST", "PATCH", "DELETE", "PUT", "HEAD"} {
			get(method, path, false, 401)
			get(method, path, true, 405)
		}
		get("GET", path, true, 200)
		get("GET", path+"/extra", true, 404)
		get("GET", path+"/", true, 404)
		get("GET", prefix+"/apps/native.example.test:80/runs", true, 400)
		get("GET", prefix+"/apps/missing.example.test/runs", true, 404)
		get("GET", prefix+"/apps/orphan.example.test/runs", true, 503)
	}
	if before != sha256.Sum256(readRunsFile(t, path)) {
		t.Fatal("immutable source changed")
	}
}
