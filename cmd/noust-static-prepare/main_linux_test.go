// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

//go:embed testdata/repo
var fixture embed.FS

const (
	treeSHA  = "25ad1297badcedc2a58dd2d56f08d8acd8fe912a5ea87f78a9c2e808e03775bf"
	indexSHA = "c54e2f100ce2db2e95cf60b9e58af2e45e818aefa66be0b43f28178267f2eb1b"
)

var bg = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixturePaths(t *testing.T) (source, target string) {
	t.Helper()
	if os.Geteuid() == 0 || os.Geteuid() != os.Getuid() {
		t.Skip("ordinary private fixture owner required")
	}
	base, err := os.MkdirTemp("/tmp", "noust-artifact-test-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	source, target = filepath.Join(base, "source"), filepath.Join(base, "noust-static-artifact-sample")
	must(t, fs.WalkDir(fixture, "testdata/repo", func(n string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dest := filepath.Join(source, strings.TrimPrefix(n, "testdata/repo"))
		if d.IsDir() {
			return os.Mkdir(dest, 0700)
		}
		b, err := fixture.ReadFile(n)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, b, 0600)
	}))
	return source, target
}

func call(t *testing.T, status int, input string, args ...string) staticbuild.Plan {
	t.Helper()
	var out, stderr bytes.Buffer
	got := run(bg, args, strings.NewReader(input), &out, &stderr)
	if got != status {
		t.Fatalf("expected exit %d, got %d: %s", status, got, stderr.String())
	}
	var p staticbuild.Plan
	if status == 0 {
		if stderr.Len() != 0 || strings.Contains(out.String(), "/tmp/") {
			t.Fatal("successful plan leaked stderr or local path")
		}
		must(t, json.Unmarshal(out.Bytes(), &p))
	} else if out.Len() != 0 {
		t.Fatal("refusal exposed an unverified plan")
	}
	return p
}

func absent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal created a target")
	}
}

func TestNativeStaticCLIPlanPrepareAndVerify(t *testing.T) {
	root, output := fixturePaths(t)
	plan := call(t, 0, "", "plan", "--root", root)
	if plan.Schema != staticbuild.Version || plan.Status != staticbuild.Ready || plan.Source != staticbuild.Repo ||
		plan.Output != "apps/web/dist" || plan.Base != "apps/web" || len(plan.Required) != 0 ||
		plan.Artifact == nil || plan.Artifact.TreeSHA256 != treeSHA || plan.Artifact.IndexSHA256 != indexSHA ||
		plan.Artifact.Files != 2 {
		t.Fatalf("wrong independently pinned static plan: %+v", plan)
	}
	absent(t, output)
	asset := filepath.Join(root, "apps/web/dist/assets/theme.css")
	before, err := os.ReadFile(asset)
	must(t, err)
	must(t, os.WriteFile(asset, []byte("changed after review"), 0600))
	call(t, 1, "", "prepare", "--root", root, "--expect", plan.ReviewSHA256, "--output", output)
	absent(t, output)
	must(t, os.WriteFile(asset, before, 0600))
	got := call(t, 0, "", "prepare", "--root", root, "--expect", plan.ReviewSHA256, "--output", output)
	if !reflect.DeepEqual(got, plan) {
		t.Fatal("prepared evidence disagreed with the expected exact plan")
	}
	seen := call(t, 0, "", "verify", "--root", output, "--expect", plan.ReviewSHA256)
	if !reflect.DeepEqual(seen, plan) {
		t.Fatal("verified evidence disagreed with the prepared capture")
	}
	b, err := os.ReadFile(filepath.Join(output, "payload/assets/theme.css"))
	must(t, err)
	if !bytes.Equal(b, before) {
		t.Fatal("prepared artifact used unreviewed or fallback bytes")
	}
	if _, err := os.Lstat(filepath.Join(output, "payload/noust.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("declarations leaked into emitted payload")
	}

	// Verify compatibility with the existing private static release
	// planner without needing to stage, select, serve or change it.
	w := release.PrivateWorkspace{Root: filepath.Join(filepath.Dir(root), "legacy-proof")}
	must(t, w.Init(bg))
	pins, err := w.Plan(bg, release.Source{Dir: filepath.Join(output, "payload")})
	must(t, err)
	if pins.SHA256 != treeSHA || pins.IndexSHA256 != indexSHA {
		t.Fatal("new payload could not be independently reviewed by the existing release planner")
	}
	call(t, 1, "", "prepare", "--root", root, "--expect", plan.ReviewSHA256, "--output", output)
	again := call(t, 0, "", "verify", "--root", output, "--expect", plan.ReviewSHA256)
	if !reflect.DeepEqual(again, plan) {
		t.Fatal("rejected existing destination was altered")
	}
}

func TestNativeStaticCLIExternalCommandsNeverMaterialize(t *testing.T) {
	root, output := fixturePaths(t)
	cfg := "build:\n  base_directory: apps/web\n  publish_directory: dist\n  install: imaginary-installer --not-run\n  build: imaginary-builder\n  runtime: node@22\n"
	must(t, os.WriteFile(filepath.Join(root, "noust.yaml"), []byte(cfg), 0600))
	seen := call(t, 0, "", "plan", "--root", root)
	if seen.Status != staticbuild.External || seen.Artifact != nil || seen.Output != "apps/web/dist" ||
		!reflect.DeepEqual(seen.Required, []string{"install", "build", "runtime"}) {
		t.Fatal("requested external commands fell through to stale prebuilt output")
	}
	call(t, 1, "", "prepare", "--root", root, "--expect", seen.ReviewSHA256, "--output", output)
	absent(t, output)

	override := "build:\n  base_directory: apps/web\n  publish_directory: dist\n"
	operator := call(t, 0, override, "plan", "--root", root, "--operator", "-")
	if operator.Source != staticbuild.Operator || operator.Status != staticbuild.Ready ||
		operator.Artifact == nil || operator.Artifact.TreeSHA256 != treeSHA {
		t.Fatal("operator did not replace the repository's whole build block")
	}
	call(t, 1, "", "prepare", "--root", root, "--expect", operator.ReviewSHA256, "--output", output)
	absent(t, output)
	call(t, 0, override, "prepare", "--root", root, "--operator", "-", "--expect", operator.ReviewSHA256, "--output", output)
	call(t, 0, "", "verify", "--root", output, "--expect", operator.ReviewSHA256)
}

func TestNativeStaticCLIEnforcesExactProvenanceAndFilesystemBoundary(t *testing.T) {
	root, output := fixturePaths(t)
	p := call(t, 0, "", "plan", "--root", root)
	nested := filepath.Join(root, filepath.Base(output))
	call(t, 1, "", "prepare", "--root", root, "--expect", p.ReviewSHA256, "--output", nested)
	absent(t, nested)
	call(t, 0, "", "prepare", "--root", root, "--expect", p.ReviewSHA256, "--output", output)
	manifest := filepath.Join(output, "provenance.json")
	stamp, err := os.ReadFile(manifest)
	must(t, err)
	must(t, os.WriteFile(manifest, append(stamp, ' '), 0600))
	call(t, 1, "", "verify", "--root", output, "--expect", p.ReviewSHA256)
	must(t, os.WriteFile(manifest, stamp, 0600))
	physical := filepath.Join(output, "payload/assets/theme.css")
	must(t, os.Remove(physical)) // test-owned copy only
	must(t, os.Symlink(filepath.Join(root, "apps/web/dist/assets/theme.css"), physical))
	call(t, 1, "", "verify", "--root", output, "--expect", p.ReviewSHA256)
	if _, err := os.Readlink(physical); err != nil {
		t.Fatal("verification changed the synthetic link")
	}
}

func TestNativeStaticCLIRootPayloadOmitsBuildDeclaration(t *testing.T) {
	root, output := fixturePaths(t)
	must(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("detached root index"), 0600))
	must(t, os.WriteFile(filepath.Join(root, "noust.yaml"), []byte("build: {}\n"), 0600))
	// Remove only the fixture subdirectory that would otherwise look
	// like unrelated public input when selecting the repository root.
	must(t, os.RemoveAll(filepath.Join(root, "apps")))
	p := call(t, 0, "", "plan", "--root", root)
	if p.Output != "." || p.Source != staticbuild.None || p.Document != "noust.yaml" || p.DocumentSHA256 == "" || p.Artifact.Files != 1 {
		t.Fatal("root artifact did not bind the declaration separately")
	}
	call(t, 0, "", "prepare", "--root", root, "--expect", p.ReviewSHA256, "--output", output)
	absent(t, filepath.Join(output, "payload/noust.yaml"))
	call(t, 0, "", "verify", "--root", output, "--expect", p.ReviewSHA256)
}
