// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

const rootName = "demo-example-test"

var sample = Identity{Domain: "demo.example.test", ID: "demo-example-test_20261213_140001", CreatedAt: "2026-12-13T13:59:59.123456"}

// The upstream ID can advance past created_at. This is the exact JSON from
// BackupManager._create_locked at 7dc982b8, without a trailing newline.
const sampleManifest = `{
  "manifest_version": "2.0.0",
  "id": "demo-example-test_20261213_140001",
  "domain": "demo.example.test",
  "app_name": "demo-example-test",
  "app_root": "demo-example-test",
  "app_type": "static",
  "created_at": "2026-12-13T13:59:59.123456",
  "databases": [],
  "globals": [],
  "volumes": []
}`

func pin(b []byte) Expectation {
	return Expectation{Domain: sample.Domain, ID: sample.ID, Artifact: Artifact{SizeBytes: int64(len(b)), Checksum: fmt.Sprintf("%x", sha256.Sum256(b))}, Target: EmptyTarget}
}

func file(name, data string) File {
	return File{Name: name, Size: int64(len(data)), Contents: strings.NewReader(data)}
}

func write(t *testing.T, files []File) []byte {
	t.Helper()
	var out bytes.Buffer
	info, err := WriteStatic(context.Background(), &out, sample, files)
	if err != nil || info != pin(out.Bytes()).Artifact {
		t.Fatal(err, info)
	}
	return out.Bytes()
}

func unpack(t *testing.T, b []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	raw, err := io.ReadAll(gr)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func compressed(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	gw := gzip.NewWriter(&out)
	if _, err := gw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func rejected(t *testing.T, b []byte, want Expectation) {
	t.Helper()
	plan, err := PreflightStatic(context.Background(), bytes.NewReader(b), want)
	if err == nil || plan != (Plan{}) {
		t.Fatal("expected complete refusal", err, plan)
	}
}

func TestPortableOrderAndRoundTrip(t *testing.T) {
	blob := make([]byte, 2560)
	for i := range blob {
		blob[i] = byte(i)
	}
	filenames := []string{"assets/icons/icon.svg", "assets/app.js", "index.html", "assets/bin.dat", "assets-2/empty.txt"}
	members := map[string]string{"index.html": "hello", "assets/app.js": "// sample", "assets/icons/icon.svg": "<svg/>", "assets-2/empty.txt": "", "assets/bin.dat": string(blob)}
	build := func() []byte {
		var files []File
		for _, name := range filenames {
			files = append(files, file(name, members[name]))
		}
		return write(t, files)
	}
	data := build()
	slices.Reverse(filenames)
	if !bytes.Equal(data, build()) {
		t.Fatal("non-deterministic output")
	}
	tr := tar.NewReader(bytes.NewReader(unpack(t, data)))
	for _, rel := range []string{"", "assets/", "assets-2/", "index.html", "assets/icons/", "assets/app.js", "assets/bin.dat", "assets/icons/icon.svg", "assets-2/empty.txt", payload + "/", manifestName} {
		name, content := rootName+"/"+rel, members[rel]
		if rel == payload+"/" || rel == manifestName {
			name = rel
		}
		if rel == manifestName {
			content = sampleManifest
		}
		h, err := tr.Next()
		if err != nil || h.Name != name || h.Size != int64(len(content)) || (h.Typeflag == tar.TypeDir) != strings.HasSuffix(name, "/") {
			t.Fatal("member mismatch", name, err)
		}
		b, err := io.ReadAll(tr)
		if err != nil || string(b) != content {
			t.Fatal("content mismatch", name, err)
		}
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatal("unexpected extra member", err)
	}
	for _, r := range []io.Reader{bytes.NewReader(data), iotest.OneByteReader(bytes.NewReader(data)), iotest.DataErrReader(bytes.NewReader(data))} {
		plan, err := PreflightStatic(context.Background(), r, pin(data))
		if err != nil || plan != (Plan{Version: "2.0.0", Files: 5, Directories: 3, DataBytes: 2580, Integrity: "unsigned-unsealed-sha256"}) {
			t.Fatal(err, plan)
		}
		b, _ := json.Marshal(plan)
		if strings.Contains(string(b), "demo") || strings.Contains(string(b), "assets") {
			t.Fatal("private data in plan")
		}
	}
}

func TestValidateBeforeOutput(t *testing.T) {
	ctx := context.Background()
	check := func(app Identity, files []File, want error) {
		t.Helper()
		var out bytes.Buffer
		v, err := WriteStatic(ctx, &out, app, files)
		if !errors.Is(err, want) || out.Len() != 0 || v != (Artifact{}) {
			t.Fatal(err, out.Len(), v)
		}
	}
	for _, name := range []string{"", "/absolute", "x//x", "x/", "../x", "x/../y", "x/./y", "a\\b", "a:b", ".env", "x/.hidden", "x/.git/config", "a.", "nul.txt", "COM2", "a\x00b", "a\nb", "é", "a b", strings.Repeat("a/", 16) + "b", strings.Repeat("x", 85)} {
		check(sample, []File{file("index.html", "ok"), file(name, "")}, ErrMember)
	}
	for _, names := range [][2]string{{"x", "x"}, {"x", "X"}, {"a", "a/file"}, {"a/file", "a"}, {"a/one", "A/two"}} {
		check(sample, []File{file("index.html", "ok"), file(names[0], ""), file(names[1], "")}, ErrMember)
	}
	for _, app := range []Identity{
		{Domain: "127.0.0.1", ID: "127-0-0-1_20261213_140001", CreatedAt: sample.CreatedAt},
		{Domain: "noust.backup", ID: "noust-backup_20261213_140001", CreatedAt: sample.CreatedAt},
		{Domain: "wasm.backup", ID: "wasm-backup_20261213_140001", CreatedAt: sample.CreatedAt},
		{Domain: sample.Domain, ID: "demo-example-test_20260229_140001", CreatedAt: sample.CreatedAt},
		{Domain: sample.Domain, ID: sample.ID, CreatedAt: "2026-12-13T14:00:01Z"},
		{Domain: "example.test", ID: sample.ID, CreatedAt: sample.CreatedAt},
	} {
		check(app, []File{file("index.html", "")}, ErrIdentity)
	}
	if root, err := appRoot("my--site.test", "my--site-test_20261213_140001"); err != nil || root != "my-site-test" {
		t.Fatal(root, err)
	}
	check(sample, nil, ErrMember)
	check(sample, []File{file("sub/index.html", "sample")}, ErrMember)
	for _, name := range []string{"package.json", "requirements.txt", "pyproject.toml", "next.config.js", "next.config.mjs", "vite.config.js", "vite.config.ts"} {
		check(sample, []File{file("index.html", "ok"), file(name, "")}, ErrMember)
	}
	check(sample, []File{{Name: "f"}}, ErrMember)
	for _, n := range []int64{-1, MaxFileBytes + 1} {
		check(sample, []File{{Name: "f", Size: n, Contents: strings.NewReader("")}}, ErrLimit)
	}
	var many []File
	for i := 0; i < 5; i++ {
		f := file(fmt.Sprintf("f%d", i), "")
		f.Size = MaxFileBytes
		many = append(many, f)
	}
	check(sample, many, ErrLimit)
	check(sample, make([]File, MaxFiles+1), ErrLimit)
	many = nil
	for i := 0; i < MaxEntries/3+1; i++ {
		many = append(many, file(fmt.Sprintf("dir%d/sub/f", i), ""))
	}
	check(sample, many, ErrLimit)
}

func TestPinsAndRefuseRollback(t *testing.T) {
	b := write(t, []File{file("index.html", "sample")})
	for _, state := range []TargetState{UnknownTarget, ExistingTarget, SchemaChangedTarget, 99} {
		want := pin(b)
		want.Target = state
		r := bytes.NewReader(b)
		plan, err := PreflightStatic(context.Background(), r, want)
		if err != ErrTarget || plan != (Plan{}) || r.Len() != len(b) {
			t.Fatal("read prior to target refusal")
		}
	}
	for _, n := range []int64{0, -1, int64(len(b) - 1), int64(len(b) + 1), MaxArchiveBytes + 1} {
		want := pin(b)
		want.Artifact.SizeBytes = n
		rejected(t, b, want)
	}
	for _, bad := range []string{"", strings.Repeat("x", 64), strings.Repeat("0", 64), strings.ToUpper(pin(b).Artifact.Checksum)} {
		want := pin(b)
		want.Artifact.Checksum = bad
		rejected(t, b, want)
	}
	other := pin(b)
	other.ID = "demo-example-test_20261213_140002"
	rejected(t, b, other)
	other.Domain = "demo-example.test" // same app name and ID prefix, different owner
	other.ID = sample.ID
	rejected(t, b, other)
	raw := unpack(t, b)
	if _, err := inspectBody(bytes.NewReader(raw), rootName, pin(b), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectBody(bytes.NewReader(raw), rootName, pin(b), int64(len(raw)-1)); err != ErrLimit {
		t.Fatal("expanded cap not enforced", err)
	}
}

type noProgress struct{}

func (noProgress) Read([]byte) (int, error) { return 0, nil }

type brokenSink struct{}

func (brokenSink) Write(p []byte) (int, error) { return 0, errors.New("not-public") }

type failureAtEnd struct{ r *bytes.Reader }

func (f failureAtEnd) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if f.r.Len() == 0 {
		return n, errors.New("not-public")
	}
	return n, err
}

func TestStreamErrorsAreOpaque(t *testing.T) {
	ctx := context.Background()
	for _, r := range []io.Reader{strings.NewReader(""), strings.NewReader("12"), noProgress{}, failureAtEnd{bytes.NewReader([]byte("1"))}, iotest.ErrReader(errors.New("not-public"))} {
		f := File{Name: "index.html", Size: 1, Contents: r}
		v, err := WriteStatic(ctx, io.Discard, sample, []File{f})
		if (err != ErrIO && err != ErrMember) || v != (Artifact{}) {
			t.Fatal(err, v)
		}
	}
	if v, err := WriteStatic(ctx, brokenSink{}, sample, []File{file("index.html", "x")}); err != ErrIO || v != (Artifact{}) {
		t.Fatal(err, v)
	}
	b := write(t, []File{file("index.html", "sample")})
	for _, r := range []io.Reader{noProgress{}, failureAtEnd{bytes.NewReader(b)}, iotest.ErrReader(errors.New("not-public"))} {
		if p, err := PreflightStatic(ctx, r, pin(b)); err != ErrIO || p != (Plan{}) {
			t.Fatal(err, p)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := WriteStatic(ctx, io.Discard, sample, []File{file("a", "x")}); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := PreflightStatic(ctx, bytes.NewReader(b), pin(b)); err != context.Canceled {
		t.Fatal(err)
	}
}
