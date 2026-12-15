// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesinfo

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/salman0ansari/noust-go/internal/gate"
)

func request(h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
	r.RemoteAddr = "127.0.0.1:12345"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestViewerGateAndReleaseSource(t *testing.T) {
	key, err := gate.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := gate.New(f, Wrap(http.NotFoundHandler()))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{timeline, detail + "?version=4.3.0"} {
		canonical := request(h, "GET", path, key)
		for _, route := range []string{path, strings.Replace(path, "/api/", "/api/v1/", 1)} {
			if w := request(h, "GET", route, ""); w.Code != 401 || w.Header().Get("X-Noust-Notes-Source") != "" {
				t.Fatal(route, "not gated")
			}
			got := request(h, "GET", route, key)
			if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), canonical.Body.Bytes()) ||
				got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("Content-Type") != "application/json" ||
				got.Header().Get("X-Noust-Notes-Source") != "bundled-upstream" {
				t.Fatal(route, "bad source, status or alias")
			}
		}
	}
}

func TestRangeLimitAndLookup(t *testing.T) {
	h := Wrap(http.NotFoundHandler())
	for _, tc := range []struct {
		query string
		count int
	}{
		{"", 10}, {"?limit=1", 1}, {"?limit=60", 40}, {"?limit=1&limit=1_1", 11},
		{"?since=3.3.1", 5}, {"?since=3.3.1&limit=2.00", 2}, {"?since=4.3.0", 0},
		{"?since=bad&since=4.2.0", 2}, {"?since=99.1.0", 0},
	} {
		got := request(h, "GET", timeline+tc.query, "")
		var out changelog
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Entries == nil || len(out.Entries) != tc.count || out.CurrentVersion != "4.3.0" {
			t.Fatal(tc.query, got.Code, len(out.Entries))
		}
	}
	hit := request(h, "GET", detail+"?version=0.0.0&version=4.3.0", "")
	var ok notes
	if hit.Code != 200 || json.Unmarshal(hit.Body.Bytes(), &ok) != nil || !ok.Available || ok.Entry == nil || ok.Entry.Version != "4.3.0" || ok.URL != "" || ok.Reason != "" {
		t.Fatal("missing bundled version")
	}
	miss := request(h, "GET", detail+"?version=99.0.0", "")
	var absent notes
	if miss.Code != 200 || json.Unmarshal(miss.Body.Bytes(), &absent) != nil || absent.Version != "99.0.0" || absent.Available || absent.Entry != nil || absent.URL != "" || !strings.Contains(absent.Reason, "offline") || !bytes.Contains(miss.Body.Bytes(), []byte(`"entry":null`)) {
		t.Fatal("missing offline reason")
	}
}

func TestRejectionsAndFallthrough(t *testing.T) {
	h := Wrap(http.NotFoundHandler())
	paths := map[string]string{detail: "version"}
	for _, version := range []string{"", "latest", "3", "1.2", "1.2.3.4", "1..0", "v1.2.0", "1.0.0-rc.1", "-1.0.0", "%201.2.3", "1.0.0%0A"} {
		paths[detail+"?version="+version] = "version"
		paths[timeline+"?since="+version] = "since"
	}
	for _, v := range []string{"", "0", "-1", "61", "1.1", "no", "1e1", "1_", "99999999999999999999999"} {
		paths[timeline+"?limit="+v] = "limit"
	}
	for path, field := range paths {
		got := request(h, "GET", path, "")
		var e struct {
			Error  string
			Fields map[string]string
		}
		if got.Code != 422 || json.Unmarshal(got.Body.Bytes(), &e) != nil || e.Error != "validation_error" || e.Fields[field] == "" {
			t.Fatal(path, got.Code)
		}
	}
	if w := request(h, "GET", timeline+"?since=x&limit=61", ""); w.Code != 422 || !bytes.Contains(w.Body.Bytes(), []byte(`"limit":`)) || !bytes.Contains(w.Body.Bytes(), []byte(`"since":`)) {
		t.Fatal("missing validation details")
	}
	if w := request(h, "GET", timeline+"?limit=%xx", ""); w.Code != 400 {
		t.Fatal("malformed query")
	}
	for _, route := range []string{timeline, detail} {
		if w := request(h, "POST", route, ""); w.Code != 405 || w.Header().Get("Allow") != "GET" {
			t.Fatal(route, "bad method handling")
		}
		for _, suffix := range []string{"/", "-other", "/refresh"} {
			if w := request(h, "GET", route+suffix, ""); w.Code != 404 || w.Header().Get("X-Noust-Notes-Source") != "" {
				t.Fatal("noncanonical path handled")
			}
		}
	}
}

func TestConcurrentReads(t *testing.T) {
	h := Wrap(http.NotFoundHandler())
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := request(h, "GET", timeline+"?since=4.2.0", "")
			if got.Code != 200 || !json.Valid(got.Body.Bytes()) {
				t.Error("concurrent read failed")
			}
		}()
	}
	wg.Wait()
}
