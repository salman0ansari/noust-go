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
)

type boundFixture struct {
	base, root, pin string
	workspace       release.PrivateWorkspace
	selected        release.Proof
}

func newBoundSite(t *testing.T) *boundFixture {
	t.Helper()
	root, seed := staticFixture(t)
	create := func(pin, domain string) string {
		t.Helper()
		return demoCommand(t, "edit", root, "--expect", pin, "--", "app", "create", domain, "--team", "east", "--project", "shop", "--environment", "production", "--type", "static")
	}
	base := filepath.Dir(root)
	pin := create(create(seed, "shop.example.test"), "other.test")
	f := &boundFixture{base: base, root: root, pin: pin, workspace: release.PrivateWorkspace{Root: filepath.Join(base, "PRIVATE release")}}
	if err := f.workspace.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.publish(t, "PRIVATE first")
	return f
}

func (f *boundFixture) publish(t *testing.T, body string) {
	t.Helper()
	ctx := context.Background()
	source := release.Source{Dir: filepath.Join(f.base, "PRIVATE source")}
	if err := os.MkdirAll(source.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source.Dir, "index.html"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	pin, err := f.workspace.Plan(ctx, source)
	tree := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body))))
	index := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	if err != nil || pin.SHA256 != tree || pin.IndexSHA256 != index {
		t.Fatal("tree or index not independently confirmed")
	}
	selected, err := f.workspace.Publish(ctx, source, pin)
	if err != nil || selected.Current == "" {
		t.Fatal("fixture publication failed")
	}
	f.selected = selected
}

func (f boundFixture) args(verify bool) []string {
	args := []string{"review-local", "--app", "shop.example.test", "--team", "east", "--project", "shop", "--environment", "production",
		"--static-root", f.root, "--expect", f.pin, "--root", f.workspace.Root,
		"--current", f.selected.Current, "--sha256", f.selected.SHA256, "--index-sha256", f.selected.IndexSHA256}
	if verify {
		args[0] = "verify-local"
		args = append(args, "--review", "-")
	}
	return args
}

func replaceFlag(args []string, key, value string) []string {
	out := slices.Clone(args)
	idx := slices.Index(out, key)
	if idx < 1 {
		panic("fixture missing flag")
	}
	out[idx+1] = value
	return out
}

func (f boundFixture) call(t *testing.T, args []string, input string, want int) string {
	t.Helper()
	before := siteFingerprint(t, f.base)
	var out, errs bytes.Buffer
	in := strings.NewReader(input)
	code := runSiteBinding(context.Background(), args, in, &out, &errs)
	if code != want || (want == 0) != (errs.Len() == 0) || (want == 0) != (out.Len() > 0) || siteFingerprint(t, f.base) != before {
		t.Fatalf("unexpected side effect or exit %d; expected %d, stderr=%s", code, want, errs.String())
	}
	if want == 2 && in.Len() != len(input) {
		t.Fatal("invalid arguments consumed stdin")
	}
	for _, s := range []string{"PRIVATE", f.base, "inventory_identity", "path", "credential", "Bearer"} {
		if strings.Contains(out.String()+errs.String(), s) {
			t.Fatal("private detail leaked")
		}
	}
	if code != 0 && (strings.Contains(errs.String(), "shop.example.test") || strings.Contains(errs.String(), f.pin)) {
		t.Fatal("echoed a failed request")
	}
	return out.String()
}

func TestSiteBindingReviewAndReopen(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "invalid")
	f := newBoundSite(t)
	args, verify := f.args(false), f.args(true)
	review := f.call(t, args, "not read", 0)
	if string(siteCLI(t, context.Background(), args, 0)) != review || f.call(t, args, "", 0) != review {
		t.Fatal("review changed on reopen")
	}
	var facts siteReview
	var fields map[string]any
	if json.Unmarshal([]byte(review), &facts) != nil || json.Unmarshal([]byte(review), &fields) != nil || len(fields) != 12 ||
		!facts.LocalOnly || facts.Version != 1 || facts.InventorySHA != f.pin || facts.Domain != "shop.example.test" || facts.Team != "east" ||
		facts.Project != "shop" || facts.Environment != "production" || facts.Current != f.selected.Current || facts.Tree != f.selected.SHA256 ||
		facts.Index != f.selected.IndexSHA256 || facts.IndexBytes != f.selected.IndexBytes || !siteDigest(facts.Seal) {
		t.Fatal("incomplete review")
	}
	verified := f.call(t, verify, review, 0)
	var receipt siteVerified
	fields = nil
	if json.Unmarshal([]byte(verified), &receipt) != nil || json.Unmarshal([]byte(verified), &fields) != nil || len(fields) != 12 ||
		!receipt.Verified || receipt.siteFacts != facts.siteFacts || receipt.IndexBytes != facts.IndexBytes || strings.Contains(verified, "seal") {
		t.Fatal("invalid verification receipt")
	}
	reordered := append([]string{"verify-local"}, verify[len(verify)-2:]...)
	reordered = append(reordered, verify[1:len(verify)-2]...)
	if got := f.call(t, reordered, strings.TrimSuffix(review, "\n"), 0); got != verified {
		t.Fatal("unstable verification")
	}
	f.call(t, verify, verified, 1)
	other := f.call(t, replaceFlag(args, "--app", "other.test"), "", 0)
	if other == review || strings.Contains(other, facts.Seal) {
		t.Fatal("same seal on second registration")
	}
	f.call(t, verify, other, 1)
	// Even with the public fields transposed to match, the seal cannot
	// migrate between two real apps on the same inventory and selection.
	f.call(t, verify, strings.Replace(other, "other.test", "shop.example.test", 1), 1)
	f.call(t, replaceFlag(args, "--team", "default"), "", 1)
	f.call(t, replaceFlag(args, "--app", "absent.test"), "", 1)
	f.call(t, replaceFlag(args, "--environment", "staging"), "", 1)
	f.call(t, replaceFlag(args, "--index-sha256", f.selected.SHA256), "", 1)
	f.call(t, replaceFlag(args, "--sha256", f.selected.IndexSHA256), "", 1)
	f.call(t, replaceFlag(args, "--expect", f.selected.IndexSHA256), "", 1)
}

func TestSiteBindingRejectsReplay(t *testing.T) {
	ctx := context.Background()
	f := newBoundSite(t)
	oldReview := f.call(t, f.args(false), "", 0)
	before := f.selected
	oldVerify := f.args(true)
	f.publish(t, "PRIVATE second")
	f.call(t, oldVerify, oldReview, 1)
	next := f.call(t, f.args(false), "", 0)
	f.call(t, f.args(true), next, 0)
	if _, err := f.workspace.Rollback(ctx, f.selected.Current, before.Current); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.args(true), next, 1)
	f.selected = before
	f.call(t, oldVerify, oldReview, 1)
	fresh := f.call(t, f.args(false), "", 0)
	if fresh == oldReview {
		t.Fatal("selection switch returned an old seal")
	}
	f.call(t, f.args(true), fresh, 0)
	changed := demoCommand(t, "edit", f.root, "--expect", f.pin, "--", "project", "rename", "shop", "PRIVATE rename", "--team", "east")
	f.call(t, f.args(true), fresh, 1)
	restored := demoCommand(t, "rollback", f.root, "--expect", changed, "--to", f.pin)
	if restored != f.pin {
		t.Fatal("digest not restored")
	}
	f.call(t, f.args(true), fresh, 1)
	renewed := f.call(t, f.args(false), "", 0)
	if renewed == fresh {
		t.Fatal("restored generation reused seal")
	}
	f.call(t, f.args(true), renewed, 0)
}

func TestSiteBindingRejectsAmbiguity(t *testing.T) {
	f := newBoundSite(t)
	args, verify := f.args(false), f.args(true)
	review := f.call(t, args, "", 0)
	for _, bad := range []string{
		"", review + review, review + "\n", " " + review, strings.Repeat("x", maxSiteReview+1), strings.TrimSuffix(review, "}\n"),
		strings.Replace(review, "{", `{"local_only":true,`, 1), strings.Replace(review, "{", `{"PRIVATE":false,`, 1),
		strings.Replace(review, `"domain":`, `"Domain":`, 1), strings.Replace(review, `"version":1`, `"version":2`, 1),
		strings.Replace(review, `"index_bytes":13`, `"index_bytes":12`, 1), strings.Replace(review, `"seal":"`, `"seal":"a`, 1),
		strings.Replace(review, `"local_only":true`, `"local_only":false`, 1),
	} {
		if bad == review {
			t.Fatal("ineffective mutation")
		}
		f.call(t, verify, bad, 1)
	}
	for _, bad := range [][]string{
		args[:len(args)-2], verify[:len(verify)-2], append(slices.Clone(args), "--review", "-"),
		replaceFlag(verify, "--review", "file.json"), replaceFlag(args, "--team", "EAST"), replaceFlag(args, "--app", "not-an-app.org"),
		replaceFlag(args, "--root", "relative"), replaceFlag(verify, "--static-root", f.root+"/."),
		replaceFlag(verify, "--expect", strings.Repeat("A", 64)), replaceFlag(verify, "--sha256", ""),
	} {
		f.call(t, bad, review, 2)
	}
	for _, key := range []string{"--app", "--unknown"} {
		dup := slices.Clone(verify)
		dup[3] = key
		f.call(t, dup, review, 2)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if runSiteBinding(ctx, verify, strings.NewReader(review), io.Discard, io.Discard) != 1 ||
		runSiteBinding(context.Background(), verify, badManifestIO{}, io.Discard, io.Discard) != 1 ||
		runSiteBinding(context.Background(), args, badManifestIO{}, shortSiteWriter{}, io.Discard) != 1 {
		t.Fatal("input, cancellation or output failure ignored")
	}
}

func TestSiteBindingLocksAndSwaps(t *testing.T) {
	f := newBoundSite(t)
	args, verify := f.args(false), f.args(true)
	review := f.call(t, args, "", 0)
	for _, path := range []string{f.root, f.workspace.Root} {
		dir, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		f.call(t, args, "", 1)
		f.call(t, verify, review, 1)
		if err = dir.Close(); err != nil {
			t.Fatal(err)
		}
		f.call(t, verify, review, 0)
	}
	alias := filepath.Join(f.base, "alias")
	if err := os.Symlink(f.workspace.Root, alias); err != nil {
		t.Fatal(err)
	}
	f.call(t, replaceFlag(verify, "--root", alias), review, 1)
	f.call(t, replaceFlag(verify, "--root", f.root), review, 1)
	f.call(t, replaceFlag(verify, "--root", filepath.Join(f.root, "state")), review, 1)
	swapped := replaceFlag(replaceFlag(args, "--root", f.root), "--static-root", f.workspace.Root)
	f.call(t, swapped, "", 1)
	other := newBoundSite(t)
	f.call(t, replaceFlag(verify, "--root", other.workspace.Root), review, 1)
	f.call(t, replaceFlag(verify, "--static-root", other.root), review, 1)
	f.call(t, verify, review, 0)
}
