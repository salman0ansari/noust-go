// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const nativeStaticFixtureSHA = "19bca899bb768c2cfe15d4f1b3b306e0307096c0f9bcaf7f223467c9ef583608"

type nativeStaticFile struct {
	Path   string `json:"path"`
	Body   []byte `json:"body_b64"`
	SHA256 string `json:"sha256"`
}

type nativeStaticFixture struct {
	Commit     string             `json:"commit"`
	Tree       string             `json:"tree_sha256"`
	Index      string             `json:"index_sha256"`
	TotalBytes int64              `json:"total_bytes"`
	Files      []nativeStaticFile `json:"files"`
}

type nativeStaticReceipt struct {
	LocalOnly       bool   `json:"local_only"`
	Current         string `json:"current"`
	Previous        string `json:"previous"`
	ExpectedCurrent string `json:"expected_current"`
	SHA256          string `json:"sha256"`
	IndexSHA256     string `json:"index_sha256"`
	Bytes           int64  `json:"bytes"`
	IndexBytes      int64  `json:"index_bytes"`
	Method          string `json:"method"`
	Recovery        string `json:"recovery"`
}

func nativeStaticMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func nativeStaticHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Add no environment fallback, wrapper, shell script or PATH lookup. The
// builder supplies the checksum of an absolute, prebuilt Go executable.
func nativeStaticPinCLI(t *testing.T, path, pin string) {
	t.Helper()
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(pin) != 64 {
		t.Fatal("expected an absolute Go binary and its SHA-256")
	}
	info, err := os.Lstat(path)
	nativeStaticMust(t, err)
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 128<<20 {
		t.Fatal("not a bounded regular native binary")
	}
	bin, err := os.Open(path)
	nativeStaticMust(t, err)
	defer bin.Close()
	a, err := bin.Stat()
	nativeStaticMust(t, err)
	if !os.SameFile(info, a) {
		t.Fatal("binary changed on open")
	}
	h := sha256.New()
	size, err := io.Copy(h, io.LimitReader(bin, a.Size()+1))
	nativeStaticMust(t, err)
	if size != a.Size() || hex.EncodeToString(h.Sum(nil)) != pin {
		t.Fatal("native binary pin mismatch")
	}
	build, err := buildinfo.Read(bin)
	nativeStaticMust(t, err)
	if build.Path != "github.com/salman0ansari/noust-go/cmd/noust-go" {
		t.Fatalf("unrecognized Go executable: %s", build.Path)
	}
	object, err := elf.NewFile(bin)
	nativeStaticMust(t, err)
	defer object.Close()
	libs, err := object.ImportedLibraries()
	nativeStaticMust(t, err)
	for _, lib := range libs {
		if strings.Contains(strings.ToLower(lib), "python") {
			t.Fatal("native binary links to the Python runtime")
		}
	}
}

func nativeStaticRun(t *testing.T, binary, home string, input []byte, want int, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append([]string{"release"}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(home, "data"), "NOUST_DATA_DIR=" + filepath.Join(home, "noust-data"),
		"LC_ALL=C", "TZ=UTC",
	}
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || ctx.Err() != nil {
			t.Fatalf("could not run native %s: %v", args[0], err)
		}
		code = exit.ExitCode()
	}
	if code != want || (want == 0 && (!json.Valid(stdout.Bytes()) || stderr.Len() != 0)) ||
		(want != 0 && (stdout.Len() != 0 || stderr.Len() == 0)) {
		t.Fatalf("native %s exit=%d want=%d stdout=%s stderr=%s", args[0], code, want, &stdout, &stderr)
	}
	return stdout.Bytes()
}

func nativeStaticStatus(t *testing.T, body []byte) nativeStaticReceipt {
	t.Helper()
	var out nativeStaticReceipt
	nativeStaticMust(t, json.Unmarshal(body, &out))
	if !out.LocalOnly {
		t.Fatal("missing local-only scope")
	}
	return out
}

func nativeStaticCheckProof(t *testing.T, out nativeStaticReceipt, id, previous string, fixture nativeStaticFixture) {
	t.Helper()
	if out.Current != id || out.Previous != previous || out.SHA256 != fixture.Tree ||
		out.IndexSHA256 != fixture.Index || out.Bytes != fixture.TotalBytes {
		t.Fatalf("native proof differs from independent fixture: %+v", out)
	}
}

func nativeStaticReadback(t *testing.T, root, id string, fixture nativeStaticFixture) {
	t.Helper()
	link, err := os.Readlink(filepath.Join(root, "current"))
	nativeStaticMust(t, err)
	if link != "releases/"+id {
		t.Fatalf("wanted real relative selection for %s; got %s", id, link)
	}
	for _, file := range fixture.Files {
		body, err := os.ReadFile(filepath.Join(root, "current", filepath.FromSlash(file.Path)))
		nativeStaticMust(t, err)
		if !bytes.Equal(file.Body, body) || nativeStaticHash(body) != file.SHA256 {
			t.Fatalf("inexact selected contents for %s", file.Path)
		}
	}
}

// This verification starts the actual release executable repeatedly, rather
// than calling run() or substitute service adapters. A separate in-package
// test kills phase-fenced subprocesses at deterministic durability points.
func TestNativeStaticRuntimeCLI(t *testing.T) {
	binary, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if binary == "" && pin == "" {
		t.Skip("supply the SHA-256-pinned noust-go executable (see docs/go-release-recovery.md)")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("native runtime proof must run as an ordinary user")
	}
	nativeStaticPinCLI(t, binary, pin)
	previous := os.Getenv("NOUST_TEST_STATIC_PREVIOUS_CLI")
	if previous != "" {
		nativeStaticPinCLI(t, previous, os.Getenv("NOUST_TEST_STATIC_PREVIOUS_CLI_SHA256"))
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "static-runtime", "fixture.json"))
	nativeStaticMust(t, err)
	if nativeStaticHash(raw) != nativeStaticFixtureSHA {
		t.Fatal("pinned static fixture drift")
	}
	var data struct {
		Versions map[string]nativeStaticFixture `json:"versions"`
	}
	nativeStaticMust(t, json.Unmarshal(raw, &data))
	starts := map[string]string{"clean": binary}
	if previous != "" {
		starts["pre-journal-root"] = previous
	}
	for name, bootstrap := range starts {
		t.Run(name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "noust-runtime-acceptance-")
			nativeStaticMust(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(home) })
			workspace := filepath.Join(home, "workspace")
			source := map[string]string{}
			for label, snapshot := range data.Versions {
				dir := filepath.Join(home, label)
				for _, file := range snapshot.Files {
					p := filepath.Join(dir, filepath.FromSlash(file.Path))
					nativeStaticMust(t, os.MkdirAll(filepath.Dir(p), 0700))
					nativeStaticMust(t, os.WriteFile(p, file.Body, 0600))
				}
				source[label] = dir
			}
			run := func(bin string, input []byte, want int, op string, flags ...string) []byte {
				t.Helper()
				return nativeStaticRun(t, bin, home, input, want, append([]string{op, "--root", workspace}, flags...)...)
			}
			review := func(bin, label, expected string) []byte {
				content := data.Versions[label]
				body := run(bin, nil, 0, "review-local", "--source", source[label], "--commit", content.Commit)
				pin := nativeStaticStatus(t, body)
				if pin.ExpectedCurrent != expected || pin.SHA256 != content.Tree || pin.IndexSHA256 != content.Index {
					t.Fatal("review differs from independently pinned source")
				}
				return body
			}
			publish := func(bin, label, prev string, review []byte) string {
				content := data.Versions[label]
				out := nativeStaticStatus(t, run(bin, review, 0, "publish-local",
					"--source", source[label], "--commit", content.Commit, "--sha256", content.Tree, "--review", "-"))
				if out.Current == "" || !strings.Contains(out.Current, "-"+content.Commit) || out.Current == prev {
					t.Fatal("publish lacks a distinct, actual release id")
				}
				nativeStaticCheckProof(t, out, out.Current, prev, content)
				return out.Current
			}
			check := func(label, id, method string, want int) {
				content := data.Versions[label]
				args := []string{"--current", id, "--sha256", content.Tree, "--index-sha256", content.Index,
					"--bind", "127.0.0.1:0"}
				if method == "HEAD" {
					args = append(args, "--head")
				}
				body := run(binary, nil, want, "check-local", args...)
				if want == 0 {
					out := nativeStaticStatus(t, body)
					if out.Current != id || out.Method != method || out.SHA256 != content.Tree ||
						out.IndexSHA256 != content.Index || out.IndexBytes <= 0 {
						t.Fatalf("loopback receipt differs: %+v", out)
					}
					nativeStaticReadback(t, workspace, id, content)
				}
			}

			run(bootstrap, nil, 0, "init")
			alpha := publish(bootstrap, "alpha", "", review(bootstrap, "alpha", ""))
			check("alpha", alpha, "GET", 0)

			betaReview := review(binary, "beta", alpha)
			css := filepath.Join(source["beta"], "assets", "site.css")
			original, err := os.ReadFile(css)
			nativeStaticMust(t, err)
			nativeStaticMust(t, os.WriteFile(css, []byte("body { color: red; }\n"), 0600))
			b := data.Versions["beta"]
			run(binary, betaReview, 1, "publish-local", "--source", source["beta"], "--commit", b.Commit,
				"--sha256", b.Tree, "--review", "-")
			check("alpha", alpha, "GET", 0)
			nativeStaticMust(t, os.WriteFile(css, original, 0600))

			beta := publish(binary, "beta", alpha, review(binary, "beta", alpha))
			nativeStaticCheckProof(t, nativeStaticStatus(t, run(binary, nil, 0, "inspect-local")), beta, "", b)
			check("beta", beta, "GET", 0)
			check("beta", beta, "HEAD", 0)
			check("alpha", alpha, "GET", 1)
			out := nativeStaticStatus(t, run(binary, nil, 0, "recover-local"))
			if out.Recovery != "none" || out.Current != beta {
				t.Fatalf("clean re-open changed the selection: %+v", out)
			}

			out = nativeStaticStatus(t, run(binary, nil, 0, "rollback-local", "--expect", beta, "--id", alpha))
			nativeStaticCheckProof(t, out, alpha, beta, data.Versions["alpha"])
			check("alpha", alpha, "GET", 0)
			check("beta", beta, "HEAD", 1)
			out = nativeStaticStatus(t, run(binary, nil, 0, "recover-local"))
			if out.Recovery != "none" || out.Current != alpha {
				t.Fatalf("clean re-open after rollback differs: %+v", out)
			}
			for _, name := range []string{"config", "data", "noust-data"} {
				if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ambient state path %q was used: %v", name, err)
				}
			}
		})
	}
}
