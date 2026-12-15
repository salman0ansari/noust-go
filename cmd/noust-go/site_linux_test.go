// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/siteplan"
)

type shortSiteWriter struct{}

func (shortSiteWriter) Write([]byte) (int, error) { return 0, nil }

func siteCLI(t *testing.T, ctx context.Context, args []string, want int) []byte {
	t.Helper()
	var out, errs bytes.Buffer
	code := run(ctx, append([]string{"site"}, args...), &out, &errs)
	if code != want || (code == 0) != (errs.Len() == 0) || (code != 0) != (out.Len() == 0) ||
		strings.Contains(out.String()+errs.String(), "PRIVATE") {
		t.Fatalf("site command returned %d for %d arguments, wanted %d with safe output", code, len(args), want)
	}
	return out.Bytes()
}

func TestSitePlanArguments(t *testing.T) {
	ctx := context.Background()
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}, {"plan-local", "-h"}, {"plan-local", "--help"}} {
		if string(siteCLI(t, ctx, args, 0)) != siteHelp {
			t.Fatal("unexpected site help")
		}
	}
	if runSite(ctx, nil, badManifestIO{}, io.Discard) != 1 {
		t.Fatal("help write failure ignored")
	}
	good := []string{"plan-local", "--domain", "app.test", "--project-id", "11", "--environment-id", "111",
		"--root", "/tmp/PRIVATE", "--current", "20260208-215536-nogit", "--sha256", strings.Repeat("a", 64), "--index-sha256", strings.Repeat("b", 64)}
	for _, args := range [][]string{{"plan-local"}, {"install"}, {"plan-local", "--reload"}, {"apply", "--help"}, good[1:], good[:14], append(slices.Clone(good), "--json")} {
		siteCLI(t, ctx, args, 2)
	}
	for i := 1; i < len(good); i += 2 {
		siteCLI(t, ctx, slices.Delete(slices.Clone(good), i, i+2), 2)
		for _, bad := range []string{"", "--reload"} {
			args := slices.Clone(good)
			args[i+1] = bad
			siteCLI(t, ctx, args, 2)
		}
	}
	for index, bad := range map[int][]string{
		0:  {"serve", "apply", "plan", "--help"},
		1:  {"--listen", "--reload", "--config", "--template", "--output", "--publish", "--root"},
		2:  {"APP.test", "app.com", "app.test:80", "app.test.", "https://app.test/", "*.app.test", "a..test", "PRIVATE"},
		4:  {"-1", "01", "0", "+2", "9007199254740992"},
		6:  {"0", "3.0", " 12", "9007199254740992"},
		8:  {"/", "relative", "/tmp/./PRIVATE", "/tmp/../PRIVATE", "/tmp/PRIVATE/", "/tmp/\x00PRIVATE", "/" + strings.Repeat("A", 4095)},
		10: {"PRIVATE", "20260229-000000-nogit", "20261213-140001-nogit-0"},
		12: {strings.Repeat("A", 64), strings.Repeat("z", 64), strings.Repeat("a", 63)},
		14: {strings.Repeat("B", 64), strings.Repeat("b", 65)},
	} {
		for _, v := range bad {
			args := slices.Clone(good)
			args[index] = v
			siteCLI(t, ctx, args, 2)
		}
	}
}

// Take a fingerprint of names, links, inodes, sizes, data, permissions and
// modification times. A read may advance the access time, which is ignored.
func siteFingerprint(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q:%d:%d:%d:%d\n", path, info.Sys().(*syscall.Stat_t).Ino, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link=%q\n", target)
		} else if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "digest=%x\n", sha256.Sum256(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestSitePlanLocal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary user")
	}
	ctx := context.Background()
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "PRIVATE-workspace")
	src := release.Source{Dir: filepath.Join(base, "source")}
	w := release.PrivateWorkspace{Root: root}
	if err := w.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(src.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", filepath.Join(base, "PRIVATE-no-database"))
	args := []string{"plan-local", "--domain", "demo.example.test", "--project-id", "11", "--environment-id", "111",
		"--root", root, "--current", "20261119-000000-nogit", "--sha256", strings.Repeat("0", 64), "--index-sha256", strings.Repeat("1", 64)}
	siteCLI(t, ctx, args, 1) // no selected release
	publish := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src.Dir, "index.html"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		expectedTree := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body))))
		expectedIndex := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		pin, err := w.Plan(ctx, src)
		if err != nil || pin.SHA256 != expectedTree || pin.IndexSHA256 != expectedIndex {
			t.Fatal("fixture pins differ")
		}
		proof, err := w.Publish(ctx, src, pin)
		if err != nil || proof.Current == "" {
			t.Fatal("setup failed")
		}
		args[10], args[12], args[14] = proof.Current, expectedTree, expectedIndex
	}
	publish("PRIVATE-data")
	before := siteFingerprint(t, base)
	got := siteCLI(t, ctx, args, 0)
	var report siteReport
	var fields map[string]any
	if json.Unmarshal(got, &report) != nil || json.Unmarshal(got, &fields) != nil || len(fields) != 13 ||
		!report.LocalOnly || report.ScopeSource != "caller_declaration" || report.SHA256 != args[12] || report.IndexSHA256 != args[14] ||
		bytes.Contains(got, []byte(base)) || bytes.Contains(got, []byte("seal")) {
		t.Fatal("expected bounded, redacted proof")
	}
	expected := siteplan.Site{Owner: siteplan.Owner{ProjectID: 11, EnvironmentID: 111}, Domain: args[2], ReleaseID: args[10],
		Indexed: []siteplan.Directory{siteplan.Root}, Publish: siteplan.Root}
	if !report.PreviewOnly || siteplan.Verify(expected, report.Plan) != nil {
		t.Fatal("plan differs from declared scope")
	}
	reordered := append([]string{"plan-local"}, args[9:]...)
	reordered = append(reordered, args[1:9]...)
	if !bytes.Equal(got, siteCLI(t, ctx, reordered, 0)) {
		t.Fatal("order changed report")
	}
	modified := func(index int, value string) []string { next := slices.Clone(args); next[index] = value; return next }
	if bytes.Equal(got, siteCLI(t, ctx, modified(4, "9007199254740991"), 0)) {
		t.Fatal("review ignored declared scope")
	}
	for _, bad := range [][]string{
		modified(8, filepath.Join(base, "PRIVATE-missing")), modified(8, src.Dir),
		modified(10, "20240101-000000-nogit"), modified(12, strings.Repeat("0", 64)), modified(14, strings.Repeat("1", 64)),
	} {
		siteCLI(t, ctx, bad, 1)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	siteCLI(t, stopped, args, 1)
	if runSite(ctx, args, shortSiteWriter{}, io.Discard) != 1 {
		t.Fatal("ignored incomplete stdout")
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		t.Fatal("fixture locking unavailable")
	}
	siteCLI(t, ctx, args, 1)
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if before != siteFingerprint(t, base) {
		t.Fatal("planning changed private state")
	}

	link := filepath.Join(base, "PRIVATE-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	siteCLI(t, ctx, modified(8, link), 1)
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	siteCLI(t, ctx, args, 1)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := slices.Clone(args)
	publish("PRIVATE-next")
	siteCLI(t, ctx, old, 1)
	siteCLI(t, ctx, args, 0)
	target := filepath.Join(root, "releases", args[10], "index.html")
	if err := os.WriteFile(target, []byte("PRIVATE-edit"), 0600); err != nil {
		t.Fatal(err)
	}
	siteCLI(t, ctx, args, 1)
	if err := os.WriteFile(target, []byte("PRIVATE-next"), 0600); err != nil {
		t.Fatal(err)
	}
	siteCLI(t, ctx, args, 0)
	if err := os.WriteFile(filepath.Join(root, "served", args[10]), []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	siteCLI(t, ctx, args, 1)
}
