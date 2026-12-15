// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func exportFixture(t *testing.T) (string, [2]string) {
	t.Helper()
	base := t.TempDir()
	if !ordinaryUser(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()) || !strings.HasPrefix(base, "/tmp/") {
		t.Skip("export requires a private /tmp fixture under an ordinary user")
	}
	requireStage(t, os.Chmod(base, 0700))
	roots := [2]string{filepath.Join(base, "snapshot"), filepath.Join(base, "release")}
	for i, marker := range []string{".noust-snapshot-v1", ".noust-go-static-v1"} {
		requireStage(t, os.Mkdir(roots[i], 0700))
		requireStage(t, os.WriteFile(filepath.Join(roots[i], marker), []byte("PRIVATE"), 0600))
	}
	dir, err := os.MkdirTemp(base, "noust-export-")
	requireStage(t, err)
	return filepath.Join(dir, exportName), roots
}

func exportFiles() []File {
	return []File{file("assets/icons/x.bin", "\x00\xff"), file("empty.css", ""), file("index.html", "PRIVATE")}
}

func TestExportDeterministicAndRestorable(t *testing.T) {
	archive := write(t, exportFiles())
	for i := 0; i < 2; i++ {
		dst, roots := exportFixture(t)
		files := exportFiles()
		if i != 0 {
			slices.Reverse(files)
		}
		got, err := ExportStatic(context.Background(), dst, sample, files, roots)
		requireStage(t, err)
		if got.Artifact != pin(archive).Artifact || got.Files != 3 || got.Directories != 2 ||
			got.DataBytes != 9 || got.Integrity != "unsigned-unsealed-sha256" || got.Version != Version {
			t.Fatal("wrong compressed pins or plan")
		}
		raw, err := json.Marshal(got)
		requireStage(t, err)
		for _, s := range []string{"PRIVATE", sample.Domain, sample.ID, "/tmp/", "index.html", "assets/", "x.bin", "empty.css", exportName} {
			if bytes.Contains(raw, []byte(s)) {
				t.Fatal("receipt includes private values")
			}
		}
		entries, err := os.ReadDir(filepath.Dir(dst))
		requireStage(t, err)
		fi, err := os.Lstat(dst)
		requireStage(t, err)
		if len(entries) != 1 || fi.Mode() != 0600 || fi.Sys().(*syscall.Stat_t).Nlink != 1 || fi.Size() != got.SizeBytes {
			t.Fatal("artifact not isolated")
		}
		if r, err := ExportStatic(context.Background(), dst, sample, exportFiles(), roots); err != ErrExportConflict || r != (ExportReceipt{}) {
			t.Fatal("existing artifact accepted")
		}
		data, err := os.ReadFile(dst)
		requireStage(t, err)
		if !bytes.Equal(data, archive) {
			t.Fatal("different from pinned portable stream")
		}
		inspect := runCLI(t, cliArgs(data, ""), bytes.NewReader(data), 0)
		site := disposable(t)
		stage := runCLI(t, cliArgs(data, site), bytes.NewReader(data), 0)
		if inspect["files"] != float64(3) || stage["activated"] != false || stage["index_bytes"] != float64(7) ||
			stage["release_sha256"] != releasePlan(t, filepath.Join(t.TempDir(), "app"), site).ReleaseSHA256 {
			t.Fatal("inspect, stage or independent release review mismatch")
		}
		for name, want := range map[string]string{"assets/icons/x.bin": "\x00\xff", "empty.css": "", "index.html": "PRIVATE"} {
			b, err := os.ReadFile(filepath.Join(site, name))
			if err != nil || string(b) != want {
				t.Fatal("restored bytes mismatch")
			}
		}
		t.Logf("repeat %d: %d compressed bytes sha256=%s; release=%s", i+1, got.SizeBytes, got.Checksum, stage["release_sha256"])
	}
}

func TestExportProfileBeforeInput(t *testing.T) {
	dst, roots := exportFixture(t)
	src := new(forbiddenInput)
	index := File{"index.html", 1, src}
	reject := func(app Identity, files []File, want error) {
		t.Helper()
		got, err := ExportStatic(context.Background(), dst, app, files, roots)
		if err != want || got != (ExportReceipt{}) || src.reads.Load() != 0 {
			t.Fatal("accepted invalid profile or consumed input", err)
		}
		assertEmpty(t, dst)
	}
	reject(Identity{"other.example", "other-example_20261213_140001", sample.CreatedAt}, []File{index}, ErrIdentity)
	reject(Identity{sample.Domain, sample.ID, "PRIVATE"}, []File{index}, ErrIdentity)
	reject(Identity{sample.Domain, "PRIVATE", sample.CreatedAt}, []File{index}, ErrIdentity)
	reject(sample, nil, ErrMember)
	reject(sample, []File{file("index.html", "")}, ErrMember)
	for _, name := range []string{"", ".env", "../outside", "assets/.hidden", "/etc", "index.html", "INDEX.html", "package.json", "CON.txt", strings.Repeat("a", 90)} {
		reject(sample, []File{index, {name, 0, src}}, ErrMember)
	}
	for _, size := range []int64{-1, stageMaxFile + 1, 1<<63 - 1} {
		reject(sample, []File{{"index.html", size, src}}, ErrLimit)
	}
	files := []File{index}
	for i := 0; i < 4; i++ {
		files = append(files, File{fmt.Sprintf("f%d", i), stageMaxFile, src})
	}
	reject(sample, files, ErrLimit)
	reject(sample, make([]File, stageMaxEntries+1), ErrLimit)
	files = []File{index}
	for i := 1; i < stageMaxEntries; i++ {
		files = append(files, File{fmt.Sprintf("a/f%d", i), 0, src})
	}
	reject(sample, files, ErrLimit) // inferred directory is entry 1025
	if err := exportProfile(sample, files[:len(files)-1]); err != nil {
		t.Fatal("exact profile boundary", err)
	}
}

func TestExportClientFailuresAndRetry(t *testing.T) {
	dst, roots := exportFixture(t)
	for _, v := range []struct {
		file File
		want error
	}{
		{File{"index.html", 2, strings.NewReader("x")}, ErrMember},
		{File{"index.html", 1, strings.NewReader("xy")}, ErrMember},
		{File{"index.html", 1, new(forbiddenInput)}, ErrIO},
	} {
		got, err := ExportStatic(context.Background(), dst, sample, []File{v.file}, roots)
		if got != (ExportReceipt{}) || err != v.want {
			t.Fatal("client failure did not abort cleanly", err)
		}
		assertEmpty(t, dst)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := ExportStatic(ctx, dst, sample, exportFiles(), roots); err != context.Canceled || got != (ExportReceipt{}) {
		t.Fatal("canceled export not refused")
	}
	assertEmpty(t, dst)
	_, err := ExportStatic(context.Background(), dst, sample, exportFiles(), roots)
	requireStage(t, err)
}

func TestExportConcurrentSingleWinner(t *testing.T) {
	dst, roots := exportFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 6)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := ExportStatic(context.Background(), dst, sample, exportFiles(), roots)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrExportConflict) {
			t.Fatal("unexpected racing failure", err)
		}
	}
	data, err := os.ReadFile(dst)
	if winners != 1 || err != nil || !bytes.Equal(data, write(t, exportFiles())) {
		t.Fatal("expected exactly one unchanged artifact")
	}
}
