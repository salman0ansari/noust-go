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
	"testing"

	"github.com/salman0ansari/noust-go/internal/release"
)

func localCommand(t *testing.T, ctx context.Context, want int, args ...string) []byte {
	t.Helper()
	var out, errs bytes.Buffer
	got := run(ctx, args, &out, &errs)
	if got != want || (got == 0) != (errs.Len() == 0) || (got == 0) != (out.Len() > 0) {
		t.Fatalf("unexpected exit or output: got %d want %d", got, want)
	}
	for _, private := range []string{"PRIVATE", "Bearer ", "Authorization:", "http://"} {
		if strings.Contains(out.String()+errs.String(), private) {
			t.Fatal("private operation leaked data")
		}
	}
	return out.Bytes()
}

func TestReleaseCheckUsage(t *testing.T) {
	ctx := context.Background()
	for _, args := range [][]string{{"--help"}, {"release", "--help"}, {"release", "check-local", "--help"}, {"release", "check-local", "-h"}, {"release", "check-local", "help"}} {
		if !bytes.Contains(localCommand(t, ctx, 0, args...), []byte(release.CheckUsage)) {
			t.Fatal("missing check-local usage")
		}
	}
	if run(ctx, []string{"release", "check-local", "--help"}, shortSiteWriter{}, io.Discard) != 1 {
		t.Fatal("short help write")
	}
	good := []string{"release", "check-local", "--root", "/tmp/PRIVATE", "--current", "20261231-235959-abcdef0-1",
		"--sha256", strings.Repeat("a", 64), "--index-sha256", strings.Repeat("b", 64), "--bind", "127.0.0.1:0"}
	if _, ok := parseReleaseCheck(good[2:]); !ok {
		t.Fatal("review rejected")
	}
	for i := 2; i < len(good); i += 2 {
		localCommand(t, ctx, 2, slices.Delete(slices.Clone(good), i, i+2)...)
		for _, bad := range []string{"", "--head"} {
			a := slices.Clone(good)
			a[i+1] = bad
			localCommand(t, ctx, 2, a...)
		}
	}
	for i, bad := range map[int][]string{
		2:  {"--source", "--host", "--port", "--output", "--token", "--current", "--url", "--help", "--bind", "--root=/tmp"},
		3:  {"/", "PRIVATE", "/tmp/../PRIVATE", "/tmp/PRIVATE/", "/tmp/PRIVATE\x00", "/" + strings.Repeat("a", 4095)},
		5:  {"wrong", "20260229-000000-nogit", "20261201-000000-abcdefa-0", "20261201-240101-nogit"},
		7:  {strings.Repeat("a", 63), strings.Repeat("A", 64)},
		9:  {strings.Repeat("b", 65), strings.Repeat("z", 64)},
		11: {"0.0.0.0:0", "localhost:0", "[::1]:0", "127.0.0.1:80", "127.0.0.2:0", "127.0.0.1:00", "127.0.0.1:0/", "192.0.2.1:0"},
	} {
		for _, s := range bad {
			a := slices.Clone(good)
			a[i] = s
			localCommand(t, ctx, 2, a...)
		}
	}
	for _, tail := range [][]string{{"--head=false"}, {"--head", "--head"}, {"--bind", "127.0.0.1:0"}, {"--help"}, {"--body"}, {"--head", "--root", "/tmp"}} {
		localCommand(t, ctx, 2, append(slices.Clone(good), tail...)...)
	}
	localCommand(t, ctx, 2, append(good, "--sha256")...)
	localCommand(t, ctx, 2, append(good[:10:10], "--head", "--head")...)
}

func TestReleaseCheckLocal(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("ordinary user required")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "PRIVATE-app")
	src := filepath.Join(tmp, "PRIVATE-dist")
	t.Setenv("NOUST_DATA_DIR", filepath.Join(tmp, "PRIVATE-not-a-snapshot"))
	if os.Chmod(tmp, 0700) != nil || os.Mkdir(src, 0700) != nil {
		t.Fatal("fixture directory")
	}
	localCommand(t, ctx, 0, "release", "init", "--root", root)
	expected := func(body string) (string, string) {
		tree := fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body)
		return fmt.Sprintf("%x", sha256.Sum256([]byte(tree))), fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	}
	publish := func(body string) []string {
		t.Helper()
		if os.WriteFile(filepath.Join(src, "index.html"), []byte(body), 0600) != nil {
			t.Fatal("fixture index")
		}
		tree, index := expected(body)
		var pin release.Pin
		raw := localCommand(t, ctx, 0, "release", "review-local", "--root", root, "--source", src)
		if json.Unmarshal(raw, &pin) != nil || pin.SHA256 != tree || pin.IndexSHA256 != index {
			t.Fatal("unapproved review")
		}
		proof, err := (release.PrivateWorkspace{Root: root}).Publish(ctx, release.Source{Dir: src}, pin)
		if err != nil || !proof.Changed {
			t.Fatal("fixture selection")
		}
		return []string{"release", "check-local", "--root", root, "--current", proof.Current, "--sha256", tree, "--index-sha256", index, "--bind", "127.0.0.1:0"}
	}
	probe := func(ctx context.Context, args []string, code int, body string) {
		t.Helper()
		before := siteFingerprint(t, tmp)
		raw := localCommand(t, ctx, code, args...)
		if siteFingerprint(t, tmp) != before {
			t.Fatal("check modified workspace or source")
		}
		if code != 0 {
			return
		}
		var receipt releaseCheckReceipt
		var fields map[string]any
		method := "GET"
		if slices.Contains(args, "--head") {
			method = "HEAD"
		}
		tree, index := expected(body)
		want := releaseCheckReceipt{LocalOnly: true, Method: method, Current: args[slices.Index(args, "--current")+1], SHA256: tree, IndexSHA256: index, IndexBytes: int64(len(body))}
		if json.Unmarshal(raw, &fields) != nil || len(fields) != 6 || json.Unmarshal(raw, &receipt) != nil || receipt != want ||
			bytes.Contains(raw, []byte(tmp)) || bytes.Contains(raw, []byte("seal")) || bytes.Contains(raw, []byte("127.0.")) {
			t.Fatal("unsafe or incorrect delivery proof")
		}
	}
	const first = "PRIVATE-first"
	const second = "PRIVATE-second"
	a := publish(first)
	probe(ctx, a, 0, first)
	probe(ctx, slices.Insert(slices.Clone(a), 2, "--head"), 0, first)
	for _, i := range []int{5, 7, 9} {
		bad := slices.Clone(a)
		bad[i] = strings.Repeat("0", 64)
		if i == 5 {
			bad[i] = "20000101-000000-nogit"
		}
		probe(ctx, bad, 1, "")
		probe(ctx, append(bad, "--head"), 1, "")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	probe(canceled, a, 1, "")
	expired, cancel := context.WithTimeout(ctx, -1)
	defer cancel()
	probe(expired, a, 1, "")
	if run(ctx, a, shortSiteWriter{}, io.Discard) != 1 {
		t.Fatal("short receipt write")
	}
	b := publish(second)
	probe(ctx, a, 1, "")
	probe(ctx, b, 0, second)
	probe(ctx, append(slices.Clone(b), "--head"), 0, second)
	localCommand(t, ctx, 0, "release", "rollback-local", "--root", root, "--expect", b[5], "--id", a[5])
	probe(ctx, b, 1, "")
	probe(ctx, a, 0, first)
	if os.WriteFile(filepath.Join(root, "releases", a[5], "index.html"), []byte("PRIVATE-wrong"), 0600) != nil {
		t.Fatal("tamper fixture")
	}
	probe(ctx, a, 1, "")
	probe(ctx, append(a, "--head"), 1, "")
}
