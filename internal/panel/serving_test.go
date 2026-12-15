// SPDX-License-Identifier: AGPL-3.0-or-later

package panel

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"
)

func TestCompactResponse(t *testing.T) {
	for _, v := range []any{nil, 123, "a\n<tag>", map[string]any{"nested": []int{1, 2}}, json.RawMessage("{\n  \"x\": 1}")} {
		want, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		respond(w, 422, v)
		if w.Code != 422 || w.Header().Get("Content-Type") != "application/json" || !bytes.Equal(w.Body.Bytes(), want) {
			t.Fatalf("compact response changed: %d %q", w.Code, w.Body.Bytes())
		}
	}
	w := httptest.NewRecorder()
	respond(w, 200, make(chan int))
	if w.Code != 500 || w.Body.String() != `{"error":"internal","detail":"Could not encode response","hint":null,"fields":null}` {
		t.Fatalf("missing encoding error response: %d %q", w.Code, w.Body.Bytes())
	}
	writeError := &failedWriter{ResponseRecorder: httptest.NewRecorder()}
	respond(writeError, 200, 1)
	if writeError.writes != 1 {
		t.Fatal("second response attempted after transport error")
	}
}

type failedWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *failedWriter) Write([]byte) (int, error) { w.writes++; return 0, io.ErrClosedPipe }

type watchedFS struct {
	fs.FS
	largest int
}

type watchedFile struct {
	fs.File
	owner *watchedFS
}

func (f *watchedFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return &watchedFile{File: file, owner: f}, nil
}

func (f *watchedFile) Read(buf []byte) (int, error) {
	f.owner.largest = max(f.owner.largest, len(buf))
	return f.File.Read(buf)
}

func TestAssetReadBounds(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 1<<20)
	assets := &watchedFS{FS: fstest.MapFS{"assets/large.js": {Data: data}}}
	h := New(nil, assets)
	for _, method := range []string{"HEAD", "GET"} {
		r := httptest.NewRequest(method, "/assets/large.js", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
			t.Fatal(w.Code, w.Header())
		}
		if method == "HEAD" && (assets.largest != 0 || w.Body.Len() != 0) {
			t.Fatal("HEAD read asset body")
		}
		if method == "GET" && (assets.largest > 32<<10 || !bytes.Equal(data, w.Body.Bytes())) {
			t.Fatal("unbounded or incomplete asset read")
		}
	}
}
