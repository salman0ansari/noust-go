// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"database/sql"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	noustgo "github.com/salman0ansari/noust-go"
	"github.com/salman0ansari/noust-go/internal/jobs"
	"github.com/salman0ansari/noust-go/internal/panel"
	"github.com/salman0ansari/noust-go/internal/state"
)

// Measure the real serving stack, including reading the token on every GET.
// The in-process writer discards bodies without allocating a second copy.
// See bench/compare.py for the separate end-to-end loopback experiment.
type discardResponse struct {
	header http.Header
	status int
}

func (w *discardResponse) Header() http.Header { return w.header }
func (w *discardResponse) WriteHeader(n int)   { w.status = n }
func (w *discardResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return len(p), nil
}
func (w *discardResponse) ReadFrom(r io.Reader) (int64, error) { return io.Copy(io.Discard, r) }

func benchmarkSnapshot(b *testing.B) *state.Store {
	b.Helper()
	schema, err := os.ReadFile("../state/testdata/snapshot.sql")
	if err != nil {
		b.Fatal(err)
	}
	file := filepath.Join(b.TempDir(), "snapshot.db")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		b.Fatal(err)
	}
	db, err := sql.Open("sqlite3", file)
	if err != nil {
		b.Fatal(err)
	}
	// Match the benchmark shape: twelve static sites, two tags and three
	// different deployment triggers per site. No Python dependency.
	_, err = db.Exec(string(schema) + `
DELETE FROM deployments;
DELETE FROM app_tags;
DELETE FROM services;
DELETE FROM apps;
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i < 12)
INSERT INTO apps (id,domain,app_type,app_path,source,is_static,created_at,branch)
 SELECT i,printf('site%02d.example.test',i),'static',printf('/srv/example/site%02d.example.test',i),
 printf('https://git.example.test/site%02d.example.test.git',i),1,'2026-01-01T00:00:00+00:00','main' FROM n;
INSERT INTO app_tags SELECT id,'static' FROM apps;
INSERT INTO app_tags SELECT id,CASE WHEN id%2 THEN 'blue' ELSE 'green' END FROM apps;
WITH triggers(i,name) AS (VALUES(0,'cli'),(1,'panel'),(2,'webhook'))
INSERT INTO deployments (id,domain,status,triggered_by,git_commit,git_branch,started_at,finished_at,duration_s)
 SELECT 3*id-2+i,domain,'success',name,printf('%040x',100*id+i),'main',
 printf('2026-01-02T00:%02d:00+00:00',3*id-2+i),printf('2026-01-02T00:%02d:05+00:00',3*id-2+i),5 FROM apps CROSS JOIN triggers;`)
	if closeErr := db.Close(); closeErr != nil {
		b.Fatal(closeErr)
	}
	if err != nil {
		b.Fatal(err)
	}
	store, err := state.Open(file)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	return store
}

func BenchmarkViewer(b *testing.B) {
	token, err := GenerateToken()
	if err != nil {
		b.Fatal(err)
	}
	file := filepath.Join(b.TempDir(), "viewer")
	if err := os.WriteFile(file, []byte(token+"\n"), 0600); err != nil {
		b.Fatal(err)
	}
	assets := noustgo.Assets()
	db := benchmarkSnapshot(b)
	h, err := New(file, jobs.Wrap(db, panel.New(db, assets)))
	if err != nil {
		b.Fatal(err)
	}
	// Simulate one request/second so long microbenchmarks exercise the
	// production rate limiter rather than measuring refusals.
	now := time.Unix(1767225600, 0)
	h.(*gate).now = func() time.Time { now = now.Add(time.Second); return now }
	bench := func(name, method string, paths ...string) {
		b.Run(name, func(b *testing.B) {
			reqs := make([]*http.Request, len(paths))
			for i, p := range paths {
				r := httptest.NewRequest(method, "http://127.0.0.1:8080"+p, nil)
				r.RemoteAddr = "127.0.0.1:12345"
				r.Header.Set("Authorization", "Bearer "+token)
				reqs[i] = r
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				w := &discardResponse{header: make(http.Header)}
				h.ServeHTTP(w, reqs[i%len(reqs)])
				if w.status != 200 {
					b.Fatalf("HTTP %d", w.status)
				}
			}
		})
	}
	const app = "/api/apps/site01.example.test"
	paths := []string{"/api/apps", app, "/api/tags", app + "/tags", app + "/webhook/deliveries", "/api/deployments", "/api/deployments/2"}
	bench("Mixed", "GET", paths...)
	for i, name := range []string{"Apps", "App", "Tags", "AppTags", "Webhook", "Deployments", "Deployment"} {
		bench(name, "GET", paths[i])
	}
	bench("Metadata", "GET", "/api/apps/types")
	bench("Alias", "GET", "/api/v1/apps/types")
	bench("Index", "GET", "/")
	files, err := fs.ReadDir(assets, "assets")
	if err != nil {
		b.Fatal(err)
	}
	var largest string
	var size int64
	for _, e := range files {
		fi, err := e.Info()
		if err != nil {
			b.Fatal(err)
		}
		if filepath.Ext(e.Name()) == ".js" && fi.Size() > size {
			largest, size = "/assets/"+e.Name(), fi.Size()
		}
	}
	if size == 0 {
		b.Fatal("no JS bundle")
	}
	for _, m := range []string{"GET", "HEAD"} {
		bench("LargeJS"+m, m, largest)
	}
}
