// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

const crashChildMarker = "NOUST_TEST_STATIC_CRASH_CHILD"

type knownStaticFile struct {
	Path   string `json:"path"`
	Body   []byte `json:"body_b64"`
	SHA256 string `json:"sha256"`
}

type knownStaticVersion struct {
	Commit     string            `json:"commit"`
	Tree       string            `json:"tree_sha256"`
	Index      string            `json:"index_sha256"`
	TotalBytes int64             `json:"total_bytes"`
	Files      []knownStaticFile `json:"files"`
}

func crashFixtures(t *testing.T) map[string]knownStaticVersion {
	t.Helper()
	p := filepath.Join("..", "..", "cmd", "noust-go", "testdata", "static-runtime", "fixture.json")
	raw, err := os.ReadFile(p)
	must(t, err)
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != "19bca899bb768c2cfe15d4f1b3b306e0307096c0f9bcaf7f223467c9ef583608" {
		t.Fatal("pinned static fixture drift")
	}
	var doc struct {
		Versions map[string]knownStaticVersion `json:"versions"`
	}
	must(t, json.Unmarshal(raw, &doc))
	return doc.Versions
}

func crashMaterialize(t *testing.T, root string, v knownStaticVersion) {
	t.Helper()
	for _, f := range v.Files {
		p := filepath.Join(root, filepath.FromSlash(f.Path))
		must(t, os.MkdirAll(filepath.Dir(p), 0700))
		must(t, os.WriteFile(p, f.Body, 0600))
	}
}

func crashReadback(t *testing.T, w PrivateWorkspace, current string, v knownStaticVersion) {
	t.Helper()
	ctx := context.Background()
	proof, err := w.Inspect(ctx)
	must(t, err)
	if current == "" {
		if proof != (Proof{}) {
			t.Fatalf("empty selection produced nonzero proof: %+v", proof)
		}
		return
	}
	if proof.Current != current || proof.SHA256 != v.Tree ||
		proof.IndexSHA256 != v.Index || proof.Bytes != v.TotalBytes {
		t.Fatalf("unexpected selection proof: %+v", proof)
	}
	for _, f := range v.Files {
		p := filepath.Join(w.Root, "current", filepath.FromSlash(f.Path))
		got, err := os.ReadFile(p)
		must(t, err)
		sum := sha256.Sum256(got)
		if !bytes.Equal(got, f.Body) || hex.EncodeToString(sum[:]) != f.SHA256 {
			t.Fatalf("wrong contents in synthetic fixture %q", f.Path)
		}
	}
}

func crashLink(t *testing.T, root, id string) {
	t.Helper()
	link, err := os.Readlink(filepath.Join(root, "current"))
	if id == "" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("empty selection has link %q, %v", link, err)
		}
	} else if err != nil || link != "releases/"+id {
		t.Fatalf("link %q, %v, expected relative releases/%s", link, err, id)
	}
}

// The observer and child control are entirely test-side. The signal handler
// in the compiled CLI is not involved: the held writer is really SIGKILLed.
func TestStaticRecoveryCrashChild(t *testing.T) {
	if os.Getenv(crashChildMarker) != "yes" {
		return
	}
	root, target, op, phase := os.Getenv("NOUST_TEST_CRASH_ROOT"),
		os.Getenv("NOUST_TEST_CRASH_TARGET"), os.Getenv("NOUST_TEST_CRASH_OP"), os.Getenv("NOUST_TEST_CRASH_PHASE")
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || !strings.HasPrefix(root, "/tmp/") ||
		!validPath(root) || !validID(target) || (op != "activate" && op != "rollback") {
		t.Fatal("invalid disposable child input")
	}
	s, err := openStore(root)
	must(t, err)
	defer s.close()
	s.observeSwitch = func(observed string) {
		if phase == observed {
			fmt.Fprintln(os.Stdout, "phase:"+phase)
			// The parent has not permitted continuation. Yield while holding
			// the real store lock until the parent sends a terminal signal.
			for {
				time.Sleep(time.Hour)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = s.switchRelease(ctx, request{op: op, id: target, expect: s.Current}, func(ctx context.Context, id string, a artifact) error {
		_, _, err := s.indexGET(ctx, id, a)
		return err
	})
	t.Fatalf("switch returned without reaching phase %q: %v", phase, err)
}

func crashSwitch(t *testing.T, root, target, op, phase, expectBeforeKill string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestStaticRecoveryCrashChild$", "-test.timeout=35s")
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=", "HOME=" + filepath.Dir(root), "LC_ALL=C", "TZ=UTC",
		crashChildMarker + "=yes", "NOUST_TEST_CRASH_ROOT=" + root,
		"NOUST_TEST_CRASH_TARGET=" + target, "NOUST_TEST_CRASH_OP=" + op, "NOUST_TEST_CRASH_PHASE=" + phase,
	}
	reader, err := cmd.StdoutPipe()
	must(t, err)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	must(t, cmd.Start())
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	line := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(reader)
		if s.Scan() {
			line <- s.Text()
		} else {
			line <- ""
		}
	}()
	select {
	case text := <-line:
		if text != "phase:"+phase {
			t.Fatalf("child did not reach %s: %q", phase, text)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for phase %s", phase)
	}
	crashLink(t, root, expectBeforeKill)
	// Pending writer and its lock must not admit a second selection/read.
	invoke(t, 1, "inspect-local", "--root", root)
	must(t, cmd.Process.Kill())
	err = cmd.Wait()
	waited = true
	var failed *exec.ExitError
	if !errors.As(err, &failed) {
		t.Fatalf("child did not die by signal: %v, stderr=%q", err, stderr.String())
	}
	status, ok := failed.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || stderr.Len() != 0 {
		t.Fatalf("bad process exit %v, stderr=%q", status, stderr.String())
	}
	// No stale lock survives a process death, but the pending journal
	// must still fail ordinary reads before the explicit recovery step.
	invoke(t, 1, "inspect-local", "--root", root)
	invoke(t, 1, "status", "--root", root)
}

type crashRecoveryResult struct {
	LocalOnly bool   `json:"local_only"`
	Recovery  string `json:"recovery"`
	Current   string `json:"current"`
}

// A separate assembled-binary proof uses this same matrix but invokes the
// documented recovery and loopback commands in fresh release CLI processes.
func crashCLIPin(t *testing.T) string {
	t.Helper()
	path, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if path == "" && pin == "" {
		return ""
	}
	if !validPath(path) || !digestRE.MatchString(pin) {
		t.Fatal("expected an absolute CLI path and independent SHA-256")
	}
	entry, err := os.Lstat(path)
	must(t, err)
	if !entry.Mode().IsRegular() || entry.Size() <= 0 || entry.Size() > 128<<20 {
		t.Fatal("CLI pin is not a bounded regular executable")
	}
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	actual, err := f.Stat()
	must(t, err)
	if !os.SameFile(entry, actual) {
		t.Fatal("CLI changed on open")
	}
	h := sha256.New()
	size, err := io.Copy(h, io.LimitReader(f, actual.Size()+1))
	must(t, err)
	if size != actual.Size() || hex.EncodeToString(h.Sum(nil)) != pin {
		t.Fatal("CLI SHA-256 does not match")
	}
	b, err := buildinfo.Read(f)
	must(t, err)
	if b.Path != "github.com/salman0ansari/noust-go/cmd/noust-go" {
		t.Fatal("unexpected provenance for CLI")
	}
	return path
}

func crashCLI(t *testing.T, bin, root string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, bin, append([]string{"release"}, args...)...)
	command.Dir = filepath.Dir(root)
	command.Env = []string{"PATH=", "HOME=" + command.Dir, "LC_ALL=C", "TZ=UTC",
		"NOUST_DATA_DIR=" + filepath.Join(command.Dir, "noust-absent")}
	var errors bytes.Buffer
	command.Stderr = &errors
	body, err := command.Output()
	if err != nil || errors.Len() != 0 || !json.Valid(body) {
		t.Fatalf("fresh %s failed: %v %s", args[0], err, errors.String())
	}
	return body
}

func crashRecover(t *testing.T, bin, root, state, id string) {
	t.Helper()
	args := []string{"recover-local", "--root", root}
	var body []byte
	if bin == "" {
		body = invoke(t, 0, args...)
	} else {
		body = crashCLI(t, bin, root, args...)
	}
	var got crashRecoveryResult
	must(t, json.Unmarshal(body, &got))
	if got != (crashRecoveryResult{true, state, id}) {
		t.Fatalf("recovery result %+v, expected %s/%s", got, state, id)
	}
}

func crashDelivered(t *testing.T, bin, root, id string, v knownStaticVersion) {
	t.Helper()
	if bin == "" || id == "" {
		return
	}
	body := crashCLI(t, bin, root, "check-local", "--root", root, "--current", id,
		"--sha256", v.Tree, "--index-sha256", v.Index, "--bind", "127.0.0.1:0")
	var check struct {
		LocalOnly bool   `json:"local_only"`
		Current   string `json:"current"`
		Tree      string `json:"sha256"`
		Index     string `json:"index_sha256"`
		Method    string `json:"method"`
	}
	must(t, json.Unmarshal(body, &check))
	if !check.LocalOnly || check.Current != id || check.Tree != v.Tree || check.Index != v.Index || check.Method != "GET" {
		t.Fatalf("delivered recovery differs from independent pins: %+v", check)
	}
}

func TestStaticRecoveryKilledProcesses(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary Linux user")
	}
	versions := crashFixtures(t)
	bin := crashCLIPin(t)
	for _, flow := range []string{"first", "update", "rollback"} {
		for _, phase := range []string{"prepared", "switched", "accepted", "receipted"} {
			t.Run(flow+"/"+phase, func(t *testing.T) {
				ctx := context.Background()
				root, err := os.MkdirTemp("/tmp", "noust-recovery-process-")
				must(t, err)
				t.Cleanup(func() { _ = os.RemoveAll(root) })
				w := PrivateWorkspace{Root: filepath.Join(root, "app")}
				src := map[string]Source{}
				for label, v := range versions {
					source := Source{Dir: filepath.Join(root, label), Commit: v.Commit}
					crashMaterialize(t, source.Dir, v)
					src[label] = source
				}
				invoke(t, 0, "init", "--root", w.Root)
				publish := func(label string) string {
					pin, err := w.Plan(ctx, src[label])
					must(t, err)
					if pin.SHA256 != versions[label].Tree || pin.IndexSHA256 != versions[label].Index {
						t.Fatal("review disagrees with independent fixture")
					}
					result, err := w.Publish(ctx, src[label], pin)
					must(t, err)
					crashReadback(t, w, result.Current, versions[label])
					return result.Current
				}
				stage := func(label string) string {
					var res result
					must(t, json.Unmarshal(invoke(t, 0, "stage", "--root", w.Root,
						"--source", src[label].Dir, "--commit", src[label].Commit,
						"--sha256", versions[label].Tree), &res))
					if !validID(res.ID) {
						t.Fatal("invalid stage id")
					}
					return res.ID
				}

				op, before, beforeLabel, target, targetLabel := "activate", "", "", "", "alpha"
				switch flow {
				case "first":
					target = stage("alpha")
				case "update":
					before, beforeLabel, targetLabel = publish("alpha"), "alpha", "beta"
					target = stage("beta")
				case "rollback":
					op = "rollback"
					target = publish("alpha")
					before, beforeLabel = publish("beta"), "beta"
				}
				if before == target || (before == "" && flow != "first") {
					t.Fatal("bad test setup")
				}
				atKill := target
				if phase == "prepared" {
					atKill = before
				}
				crashSwitch(t, w.Root, target, op, phase, atKill)

				outcome, current, currentLabel := "restored", before, beforeLabel
				accepted := phase == "accepted" || phase == "receipted"
				if accepted {
					outcome, current, currentLabel = "completed", target, targetLabel
				}
				crashRecover(t, bin, w.Root, outcome, current)
				crashLink(t, w.Root, current)
				crashReadback(t, w, current, versions[currentLabel])
				crashDelivered(t, bin, w.Root, current, versions[currentLabel])
				crashRecover(t, bin, w.Root, "none", current)
				status := fixture{root: w.Root}.status(t)
				found := false
				for _, r := range status.Releases {
					if r.ID == target {
						found = true
						if r.Served != (accepted || op == "rollback") {
							t.Fatalf("incorrect successful receipt after recovery: %+v", r)
						}
					}
				}
				if !found {
					t.Fatal("recovery lost the target release record")
				}
				again := fixture{root: w.Root}.status(t)
				if !reflect.DeepEqual(status, again) {
					t.Fatal("reopened release inventory drift")
				}
				if flow == "update" && accepted {
					invoke(t, 0, "rollback-local", "--root", w.Root, "--expect", target, "--id", before)
					crashReadback(t, w, before, versions[beforeLabel])
				}
			})
		}
	}
}
