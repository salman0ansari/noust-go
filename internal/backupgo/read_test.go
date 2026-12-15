// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package backupgo

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
)

// Build independent tar fixtures, not via WriteStatic. Recompute the pin even
// on invalid input, so a refusal cannot be explained by a mismatched hash.
func rawArchive(t *testing.T, entries []tar.Header, manifestText string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	add := func(h tar.Header, data string) {
		h.Format = tar.FormatUSTAR
		h.Size = int64(len(data))
		if h.Mode == 0 {
			h.Mode = 0600
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if data != "" {
			if _, err := io.WriteString(w, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(tar.Header{Name: rootName + "/", Typeflag: tar.TypeDir, Mode: 0755}, "")
	for _, h := range entries {
		add(h, "")
	}
	add(tar.Header{Name: payload + "/", Typeflag: tar.TypeDir, Mode: 0755}, "")
	add(tar.Header{Name: manifestName, Typeflag: tar.TypeReg}, manifestText)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func reg(name string) tar.Header {
	return tar.Header{Name: rootName + "/" + name, Typeflag: tar.TypeReg, Mode: 0644}
}

func TestRejectUnexpectedMembers(t *testing.T) {
	file := reg("index.html")
	dir := tar.Header{Name: rootName + "/assets/", Typeflag: tar.TypeDir, Mode: 0755}
	for label, entries := range map[string][]tar.Header{
		"not-static":           {file, reg("package.json")},
		"missing-static-index": {reg("x")},
		"empty":                nil,
		"duplicate-file":       {file, file},
		"duplicate-directory":  {dir, dir, file},
		"case-fold":            {file, reg("INDEX.html")},
		"unsorted":             {reg("z"), file},
		"missing-parent":       {reg("assets/app.js")},
		"regular-parent":       {reg("a"), reg("a/file")},
		"directory-as-file":    {dir, reg("assets")},
		"parent-case":          {dir, reg("Assets/a")},
		"late-directory":       {file, dir},
		"hidden":               {reg(".env")},
		"parent":               {reg("../index")},
		"nested-hidden":        {dir, reg("assets/.git")},
		"repeated-separator":   {reg("sub//file")},
		"backslash":            {reg("a\\b")},
		"reserved":             {reg("nul.txt")},
		"absolute":             {{Name: "/index", Typeflag: tar.TypeReg}},
		"extra-root":           {{Name: "another/index", Typeflag: tar.TypeReg}},
		"early-manifest":       {{Name: manifestName, Typeflag: tar.TypeReg}, file},
		"other-payload":        {{Name: payload + "/databases/a", Typeflag: tar.TypeReg}},
		"executable":           {{Name: file.Name, Mode: 0755, Typeflag: tar.TypeReg}},
		"world-writable":       {{Name: file.Name, Mode: 0666, Typeflag: tar.TypeReg}},
		"symlink":              {{Name: file.Name, Typeflag: tar.TypeSymlink, Linkname: "other"}},
		"hardlink":             {{Name: file.Name, Typeflag: tar.TypeLink, Linkname: "other"}},
		"pipe":                 {{Name: file.Name, Typeflag: tar.TypeFifo}},
		"device":               {{Name: file.Name, Typeflag: tar.TypeChar}},
	} {
		t.Run(label, func(t *testing.T) {
			data := compressed(t, rawArchive(t, entries, sampleManifest))
			rejected(t, data, pin(data))
		})
	}
	many := make([]tar.Header, MaxFiles+1)
	for i := range many {
		many[i] = reg(fmt.Sprintf("f%04d", i))
	}
	data := compressed(t, rawArchive(t, many, sampleManifest))
	rejected(t, data, pin(data))
}

func TestOversizedHeaderRefusedBeforeBody(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := header(tw, rootName, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := header(tw, rootName+"/large", false, MaxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	// A size refusal must not need the declared body or a completed tar stream.
	b := compressed(t, buf.Bytes())
	if p, err := PreflightStatic(context.Background(), bytes.NewReader(b), pin(b)); err != ErrLimit || p != (Plan{}) {
		t.Fatal(p, err)
	}
}

func TestRejectUnexpectedManifest(t *testing.T) {
	for _, pair := range [][2]string{
		{"2.0.0", "1.0.0"}, {"static", "nodejs"}, {"demo.example.test", "demo-example.test"},
		{"140001", "140002"}, {"2026-12-13", "2026-02-31"}, {`"app_root": "demo-example-test"`, `"app_root": "OTHER"`},
		{`"app_name": "demo-example-test"`, `"app_name": "OTHER"`}, {`"id":`, `"id":"duplicate", "id":`},
		{`"databases": []`, `"databases": [{}]`}, {`"volumes": []`, `"volumes": [{}]`}, {`"globals": []`, `"globals": [{}]`},
		{"}", `,"unknown":true}`}, {sampleManifest, ""}, {sampleManifest, strings.Repeat("x", maxManifest+1)},
	} {
		body := strings.Replace(sampleManifest, pair[0], pair[1], 1)
		data := compressed(t, rawArchive(t, []tar.Header{reg("index.html")}, body))
		rejected(t, data, pin(data))
	}
}

func TestStrictEndMarkersAndChecksums(t *testing.T) {
	data := write(t, []File{file("index.html", "abc")})
	raw := unpack(t, data)
	flip := func(b []byte, at int) []byte { c := bytes.Clone(b); c[at] ^= 1; return c }
	// File data changes with otherwise valid tar and gzip checksums.
	changed := compressed(t, flip(raw, 2*block))
	rejected(t, changed, pin(data))
	surplus := append(bytes.Clone(raw), make([]byte, 20*block)...)
	for _, bad := range [][]byte{
		{1, 2, 3}, data[:1], data[:len(data)-8], data[:len(data)-1], flip(data, len(data)-8), flip(data, len(data)-1),
		append(bytes.Clone(data), 1), append(bytes.Clone(data), compressed(t, nil)...), append(bytes.Clone(data), data...),
		compressed(t, raw[:len(raw)-2*block]), compressed(t, raw[:len(raw)-block]), compressed(t, raw[:len(raw)-1]),
		compressed(t, raw[:len(raw)-4*block]), compressed(t, flip(raw, len(raw)-1)), compressed(t, flip(raw, 2)),
		compressed(t, flip(raw, 2*block+3)), compressed(t, append(bytes.Clone(raw), 0)), compressed(t, surplus),
		compressed(t, append(bytes.Clone(raw), raw...)),
	} {
		rejected(t, bad, pin(bad))
	}
}

// Reproduce the single timestamp extension and 10 KiB record padding of
// Python's PAX tarfile writer without loading Python or a binary fixture.
func withPAX(t *testing.T, raw []byte, record string) []byte {
	t.Helper()
	var ext bytes.Buffer
	tw := tar.NewWriter(&ext)
	if err := tw.WriteHeader(&tar.Header{Name: "././@PaxHeader", Format: tar.FormatUSTAR, Typeflag: tar.TypeReg, Size: int64(len(record))}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, record); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	p := ext.Bytes()[:2*block]
	p[156] = tar.TypeXHeader
	copy(p[148:156], "        ")
	sum := 0
	for _, v := range p[:block] {
		sum += int(v)
	}
	copy(p[148:156], fmt.Sprintf("%06o\x00 ", sum))
	all := append(bytes.Clone(p), raw...)
	return append(all, make([]byte, (20*block-len(all)%(20*block))%(20*block))...)
}

func TestPythonPAXSubset(t *testing.T) {
	raw := rawArchive(t, []tar.Header{reg("index.html")}, sampleManifest)
	const mtime = "27 mtime=1797163261.669439\n"
	plain := withPAX(t, raw, mtime)
	good := compressed(t, plain)
	if plan, err := PreflightStatic(context.Background(), bytes.NewReader(good), pin(good)); err != nil || plan.Files != 1 || plan.DataBytes != 0 {
		t.Fatal(plan, err)
	}
	for _, record := range []string{"13 path=abcx\n", mtime + mtime, "11 mtime=a\n", "12 mtime=1\n"} {
		b := compressed(t, withPAX(t, raw, record))
		rejected(t, b, pin(b))
	}
	plain[len(plain)-1] = 1
	bad := compressed(t, plain)
	rejected(t, bad, pin(bad))
}
