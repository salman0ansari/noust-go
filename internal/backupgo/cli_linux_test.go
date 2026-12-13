// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && (amd64 || arm64)

package backupgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cliArgs(data []byte, dst string) []string {
	want := pin(data)
	args := []string{"inspect-local", "-", "--domain", sample.Domain, "--id", sample.ID, "--size", strconv.Itoa(len(data)), "--sha256", want.Artifact.Checksum}
	if dst != "" {
		args[0] = "stage-local"
		args = append(args, "--empty", "--output", dst)
	}
	return args
}

func runCLI(t *testing.T, args []string, input io.Reader, want int) map[string]any {
	t.Helper()
	var out, stderr bytes.Buffer
	got := Run(context.Background(), args, input, &out, &stderr)
	if got != want || (got == 0) != (out.Len() > 0) || (got == 0) != (stderr.Len() == 0) {
		t.Fatalf("unexpected output streams or status %d, want %d", got, want)
	}
	for _, raw := range []string{"PRIVATE", sample.ID, sample.Domain, "/tmp/", "index.html", "assets/"} {
		if strings.Contains(out.String()+stderr.String(), raw) {
			t.Fatal("echoed path or private input")
		}
	}
	if got != 0 {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(out.Bytes(), &doc) != nil {
		t.Fatal("not JSON")
	}
	return doc
}

func TestBackupCLIInspectionAndStaging(t *testing.T) {
	dst := disposable(t)
	archive := write(t, []File{file("assets/name.txt", "PRIVATE"), file("index.html", "first")})
	meta := runCLI(t, cliArgs(archive, ""), bytes.NewReader(archive), 0)
	if len(meta) != 8 || meta["operation"] != "inspect-local" || meta["local_only"] != true ||
		meta["activated"] != false || meta["files"] != float64(2) || meta["directories"] != float64(1) ||
		meta["manifest_version"] != "2.0.0" || meta["integrity"] != "unsigned-unsealed-sha256" || meta["data_bytes"] != float64(12) {
		t.Fatal("inspection returned incorrect or excessive metadata")
	}
	assertEmpty(t, dst)
	stage := runCLI(t, cliArgs(archive, dst), bytes.NewReader(archive), 0)
	meta["operation"] = "stage-local"
	for k, v := range meta {
		if stage[k] != v {
			t.Fatalf("stage mismatch: %s", k)
		}
	}
	if len(stage) != 10 || stage["index_bytes"] != float64(5) || stage["release_sha256"] != releasePlan(t, filepath.Join(t.TempDir(), "app"), dst).ReleaseSHA256 {
		t.Fatal("tree digest disagrees with independent release review")
	}
	runCLI(t, cliArgs(archive, dst), bytes.NewReader(archive), 1)
	data, err := os.ReadFile(filepath.Join(dst, "index.html"))
	if err != nil || string(data) != "first" {
		t.Fatal("overwrote or lost staged index")
	}
}

type forbiddenInput struct{ reads atomic.Int32 }

func (b *forbiddenInput) Read([]byte) (int, error) {
	b.reads.Add(1)
	return 0, errors.New("PRIVATE_READ")
}

func TestBackupCLIInvalidBeforeInput(t *testing.T) {
	dst := disposable(t)
	valid := cliArgs(write(t, []File{file("index.html", "PRIVATE")}), dst)
	change := func(index int, newValue string) []string {
		v := append([]string(nil), valid...)
		v[index] = newValue
		return v
	}
	input := &forbiddenInput{}
	for _, args := range [][]string{
		nil, {"inspect-local"}, {"stage-local", "-"}, change(0, "restore"), change(1, "PRIVATE"), change(2, "--url"),
		change(3, "example.com"), change(3, "DEMO.example.test"), change(5, "other-example-test_20261213_140001"),
		change(7, "+11"), change(7, "0"), change(7, "01"), change(7, "-1"), change(7, ""), change(7, fmt.Sprint(MaxArchiveBytes+1)),
		change(9, strings.Repeat("A", 64)), change(9, strings.Repeat("g", 64)), change(9, "42"),
		change(10, "--yes"), change(12, "/tmp/bad"), change(12, "relative/site"),
		change(0, "inspect-local"), append(valid, "--domain", sample.Domain), append(valid, "--empty"), append(valid, "--output", dst),
		append(valid, "--force"), append(valid, "--activate"), valid[:len(valid)-2], valid[:len(valid)-1], append(append([]string(nil), valid[:10]...), valid[11:]...),
	} {
		runCLI(t, args, input, 2)
	}
	if input.reads.Load() != 0 {
		t.Fatal("read stdin on invalid arguments")
	}
	if err := os.Mkdir(dst, 0700); err != nil {
		t.Fatal(err)
	}
	runCLI(t, valid, input, 1)
	if input.reads.Load() != 0 {
		t.Fatal("read stdin despite existing target")
	}
	var out bytes.Buffer
	if Run(context.Background(), []string{"--help"}, input, &out, io.Discard) != 0 || !strings.Contains(out.String(), "stage-local") || input.reads.Load() != 0 {
		t.Fatal("help")
	}
}

// A source that marks a read past the single extra byte is rejected by
// the test even if a verifier would otherwise reject the archive correctly.
type checkedSource struct {
	reader *bytes.Reader
	over   atomic.Bool
}

func (s *checkedSource) Read(buf []byte) (int, error) {
	if s.reader.Len() == 0 {
		s.over.Store(true)
		return 0, errors.New("PRIVATE_EXCESS_READ")
	}
	return s.reader.Read(buf)
}

func TestBackupCLIRejectsChangedStreams(t *testing.T) {
	dst := disposable(t)
	data := write(t, []File{file("index.html", "PRIVATE")})
	damaged := bytes.Clone(data)
	damaged[len(damaged)-6] ^= 0xff
	for _, where := range []string{"", dst} {
		args := cliArgs(data, where)
		for _, wrong := range [][]byte{nil, data[:len(data)-1], damaged, append(bytes.Clone(data), 0), append(bytes.Clone(data), data...)} {
			runCLI(t, args, bytes.NewReader(wrong), 1)
		}
		runCLI(t, args, &forbiddenInput{}, 1)
		s := &checkedSource{reader: bytes.NewReader(append(bytes.Clone(data), 1))}
		runCLI(t, args, s, 1)
		if s.over.Load() {
			t.Fatal("read beyond size + one")
		}
		args[9] = strings.Repeat("0", 64)
		runCLI(t, args, bytes.NewReader(data), 1)
	}
	assertEmpty(t, dst)
}

type brokenReporter struct{}

func (brokenReporter) Write([]byte) (int, error) { return 0, errors.New("PRIVATE_WRITE") }

func TestBackupCLIInterruptedAndReportFailure(t *testing.T) {
	dst := disposable(t)
	data := write(t, []File{file("index.html", "PRIVATE")})
	args := cliArgs(data, dst)
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- Run(ctx, args, r, io.Discard, io.Discard) }()
	if _, err := w.Write(data[:4]); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatal("unexpected interrupted input result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation blocked on producer")
	}
	if Run(ctx, args, bytes.NewReader(data), io.Discard, io.Discard) != 1 {
		t.Fatal("ignored interrupted context")
	}
	assertEmpty(t, dst)
	for _, where := range []string{"", dst} {
		var stderr bytes.Buffer
		if Run(context.Background(), cliArgs(data, where), bytes.NewReader(data), brokenReporter{}, &stderr) != 1 ||
			strings.Contains(stderr.String(), "PRIVATE") || strings.Contains(stderr.String(), "Stage created") != (where != "") {
			t.Fatal("unclear or unredacted outcome on report failure")
		}
	}
	f, err := os.ReadFile(filepath.Join(dst, "index.html"))
	if err != nil || string(f) != "PRIVATE" {
		t.Fatal("stage missing on report failure")
	}
}
