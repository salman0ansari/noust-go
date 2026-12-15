// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
)

func requireStage(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func disposable(t *testing.T) string {
	t.Helper()
	if !ordinaryUser(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()) {
		t.Skip("staging requires an ordinary unprivileged user")
	}
	base := t.TempDir()
	if !strings.HasPrefix(base, "/tmp/") {
		t.Skip("private staging tests require a /tmp fixture")
	}
	path, err := os.MkdirTemp(base, "noust-restore-")
	requireStage(t, err)
	return filepath.Join(path, "site")
}

func stageFixture(t *testing.T) []byte {
	t.Helper()
	return write(t, []File{file("assets/icons/a.txt", "marker"), file("index.html", "hello"), file("assets/main.css", "body{}"), file("empty.txt", ""), file("nested.bin", "\x00\xff\x04")})
}

func assertEmpty(t *testing.T, dst string) {
	t.Helper()
	actual, err := os.ReadDir(filepath.Dir(dst))
	requireStage(t, err)
	if len(actual) != 0 {
		t.Fatal("staging residue")
	}
}

func releasePlan(t *testing.T, root, src string) StageReceipt {
	t.Helper()
	ctx := context.Background()
	var out, stderr bytes.Buffer
	if release.Run(ctx, []string{"init", "--root", root}, &out, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	out.Reset()
	if release.Run(ctx, []string{"plan", "--root", root, "--source", src}, &out, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	var p struct {
		SHA     string `json:"sha256"`
		Files   int    `json:"files"`
		Bytes   int64  `json:"bytes"`
		Index   int64  `json:"index_bytes"`
		Changed bool   `json:"changed"`
		Current string `json:"current"`
	}
	requireStage(t, json.Unmarshal(out.Bytes(), &p))
	if p.Changed || p.Current != "" {
		t.Fatal("release plan changed state")
	}
	if _, err := os.Lstat(filepath.Join(root, "current")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("active release")
	}
	return StageReceipt{Plan: Plan{Files: p.Files, DataBytes: p.Bytes}, ReleaseSHA256: p.SHA, IndexBytes: p.Index}
}

func TestStageRoundTripAndReleasePlan(t *testing.T) {
	dst := disposable(t)
	data := stageFixture(t)
	got, err := StageStatic(context.Background(), bytes.NewReader(data), pin(data), dst)
	requireStage(t, err)
	if got.Files != 5 || got.Directories != 2 || got.DataBytes != 20 || got.IndexBytes != 5 || len(got.ReleaseSHA256) != 64 || got.Integrity != "unsigned-unsealed-sha256" {
		t.Fatal(got)
	}
	j, _ := json.Marshal(got)
	if strings.Contains(string(j), "demo") || strings.Contains(string(j), "site") || strings.Contains(string(j), "marker") {
		t.Fatal("private values in receipt")
	}
	want := map[string]string{"assets/icons/a.txt": "marker", "index.html": "hello", "assets/main.css": "body{}", "empty.txt": "", "nested.bin": "\x00\xff\x04"}
	var files []File
	dirs := 0
	err = filepath.Walk(dst, func(path string, fi os.FileInfo, err error) error {
		requireStage(t, err)
		if fi.IsDir() {
			dirs++
			if fi.Mode() != os.ModeDir|0700 {
				t.Fatal("directory permissions")
			}
			return nil
		}
		if fi.Mode() != 0600 || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
			t.Fatal("file type or permissions")
		}
		name, err := filepath.Rel(dst, path)
		requireStage(t, err)
		content, ok := want[name]
		if !ok {
			t.Fatal("non-app member in docroot")
		}
		b, err := os.ReadFile(path)
		requireStage(t, err)
		if string(b) != content {
			t.Fatal("content changed")
		}
		files = append(files, file(name, string(b)))
		return nil
	})
	requireStage(t, err)
	if dirs != 3 || len(files) != len(want) || !bytes.Equal(write(t, files), data) {
		t.Fatal("repacking changed stored bytes")
	}
	other := releasePlan(t, filepath.Join(t.TempDir(), "release-fixture"), dst)
	if got.ReleaseSHA256 != other.ReleaseSHA256 || got.DataBytes != other.DataBytes || got.Files != other.Files || got.IndexBytes != other.IndexBytes {
		t.Fatal(got, other)
	}
	r := bytes.NewReader(data)
	if v, err := StageStatic(context.Background(), r, pin(data), dst); err != ErrStageConflict || v != (StageReceipt{}) || r.Len() != len(data) {
		t.Fatal("destination reused")
	}
}

func TestStageRejectIdentityAndPins(t *testing.T) {
	dst := disposable(t)
	data := stageFixture(t)
	for _, mutate := range []func(*Expectation){
		func(w *Expectation) { w.Target = UnknownTarget },
		func(w *Expectation) { w.Target = ExistingTarget },
		func(w *Expectation) { w.Target = SchemaChangedTarget },
		func(w *Expectation) { w.Domain = "demo-example.test" },
		func(w *Expectation) { w.ID = "demo-example-test_20261213_140002" },
		func(w *Expectation) { w.Artifact.SizeBytes-- },
		func(w *Expectation) { w.Artifact.SizeBytes = stageMaxStored + 1 },
		func(w *Expectation) { w.Artifact.Checksum = strings.Repeat("0", 64) },
	} {
		w := pin(data)
		mutate(&w)
		if v, err := StageStatic(context.Background(), bytes.NewReader(data), w, dst); err == nil || v != (StageReceipt{}) {
			t.Fatal("unexpected stage")
		}
		assertEmpty(t, dst)
	}
	empty := write(t, []File{file("index.html", ""), file("assets/site.css", "hello")})
	for _, bad := range [][]byte{empty, data[:len(data)-1], append(bytes.Clone(data), 0)} {
		if v, err := StageStatic(context.Background(), bytes.NewReader(bad), pin(bad), dst); err == nil || v != (StageReceipt{}) {
			t.Fatal("invalid artifact accepted")
		}
		assertEmpty(t, dst)
	}
	if _, err := StageStatic(context.Background(), iotestReader{}, pin(data), dst); err != ErrIO {
		t.Fatal(err)
	}
	assertEmpty(t, dst)
}

type iotestReader struct{}

func (iotestReader) Read([]byte) (int, error) { return 0, errors.New("private path or user data") }

// The source may change as soon as its first EOF is delivered. Stage must
// use the pinned copy, never rewind or fetch the caller's stream again.
type changingSource struct {
	src []byte
	pos int
	eof int
}

func (r *changingSource) Read(p []byte) (int, error) {
	if r.pos < len(r.src) {
		n := copy(p, r.src[r.pos:])
		r.pos += n
		return n, nil
	}
	r.eof++
	clear(r.src)
	return 0, io.EOF
}
func TestStageOwnsInput(t *testing.T) {
	dst := disposable(t)
	r := &changingSource{src: stageFixture(t)}
	_, err := StageStatic(context.Background(), r, pin(r.src), dst)
	requireStage(t, err)
	if r.eof != 1 || r.src[0] != 0 {
		t.Fatal("unexpected source lifetime")
	}
	s, err := os.ReadFile(filepath.Join(dst, "index.html"))
	if err != nil || string(s) != "hello" {
		t.Fatal("source change propagated")
	}
}
