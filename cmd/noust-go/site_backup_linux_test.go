// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && (amd64 || arm64)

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
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/salman0ansari/noust-go/internal/backupgo"
	"github.com/salman0ansari/noust-go/internal/release"
)

func privateBackupDir(t *testing.T, prefix string) string {
	t.Helper()
	base := t.TempDir()
	if !strings.HasPrefix(base, "/tmp/") {
		t.Skip("disposable backup fixtures require TMPDIR under /tmp")
	}
	root, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func newBackupRequest(t *testing.T, f *boundFixture) ([]string, string) {
	t.Helper()
	dst := filepath.Join(privateBackupDir(t, "noust-export-"), "site.tar.gz")
	args := f.args(true)
	args[0] = "backup-local"
	return append(args, "--output", dst), dst
}

func TestSiteBackupRoundTrip(t *testing.T) {
	t.Setenv("NOUST_DATA_DIR", "invalid")
	ctx := context.Background()
	f := newBoundSite(t)
	src := release.Source{Dir: filepath.Join(f.base, "PRIVATE source")}
	// The index stays identical across two releases. Only the nested
	// assets and an empty regular file distinguish the second tree.
	original := map[string]string{
		"index.html":          "PRIVATE first",
		"assets/img/tile.bin": "\x00\xff\x01",
		"assets/theme.css":    "body{}",
		"empty.txt":           "",
	}
	var size int64
	for name, data := range original {
		path := filepath.Join(src.Dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		size += int64(len(data))
	}
	pin, err := f.workspace.Plan(ctx, src)
	if err != nil || pin.IndexSHA256 != f.selected.IndexSHA256 || pin.SHA256 == f.selected.SHA256 {
		t.Fatal("fixture plan")
	}
	f.selected, err = f.workspace.Publish(ctx, src, pin)
	if err != nil {
		t.Fatal(err)
	}
	review := f.call(t, f.args(false), "", 0)
	if err := os.WriteFile(filepath.Join(src.Dir, "assets", "theme.css"), []byte("not the selected copy"), 0600); err != nil {
		t.Fatal(err)
	}
	args, dst := newBackupRequest(t, f)
	receipt := f.call(t, args, review, 0)
	var saved siteBackupReceipt
	var fields map[string]any
	if json.Unmarshal([]byte(receipt), &saved) != nil || json.Unmarshal([]byte(receipt), &fields) != nil ||
		len(fields) != 17 || !saved.LocalOnly || saved.Activated || saved.Operation != "backup-local" ||
		saved.Domain != "shop.example.test" || !strings.HasPrefix(saved.ID, "shop-example-test_") ||
		saved.ReleaseSHA != pin.SHA256 || saved.IndexSHA != pin.IndexSHA256 || saved.InventorySHA != f.pin ||
		saved.IndexBytes != f.selected.IndexBytes || saved.Current != f.selected.Current ||
		saved.Files != len(original) || saved.Directories != 2 || saved.DataBytes != size ||
		saved.Version != "2.0.0" || saved.Integrity != "unsigned-unsealed-sha256" ||
		strings.Contains(receipt, "assets") || strings.Contains(receipt, "\"seal\"") || strings.Contains(receipt, dst) {
		t.Fatal("wrong or overbroad backup receipt")
	}
	st, err := os.Lstat(dst)
	if err != nil || st.Mode() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal("unsafe output")
	}
	compressed, err := os.ReadFile(dst)
	if err != nil || int64(len(compressed)) != saved.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(compressed)) != saved.Checksum {
		t.Fatal("published bytes do not match independent pins")
	}
	sealed := siteFingerprint(t, filepath.Dir(dst))
	f.call(t, args, review, 1)
	base := siteFingerprint(t, f.base)
	restore := filepath.Join(privateBackupDir(t, "noust-restore-"), "site")
	pins := []string{"-", "--domain", saved.Domain, "--id", saved.ID, "--size", strconv.FormatInt(saved.SizeBytes, 10), "--sha256", saved.Checksum}
	for _, op := range []string{"inspect-local", "stage-local"} {
		params := append([]string{op}, pins...)
		if op == "stage-local" {
			params = append(params, "--empty", "--output", restore)
		}
		var report bytes.Buffer
		var result struct {
			backupgo.StageReceipt
			Activated bool `json:"activated"`
		}
		if backupgo.Run(ctx, params, bytes.NewReader(compressed), &report, io.Discard) != 0 ||
			json.Unmarshal(report.Bytes(), &result) != nil || result.Activated || result.Plan != saved.Plan {
			t.Fatal("backup consumer rejected verified artifact")
		}
		if op == "stage-local" && (result.ReleaseSHA256 != pin.SHA256 || result.IndexBytes != saved.IndexBytes) {
			t.Fatal("restored digest mismatch")
		}
	}
	for name, want := range original {
		data, err := os.ReadFile(filepath.Join(restore, name))
		if err != nil || string(data) != want {
			t.Fatal("staged content differs")
		}
	}
	restored, err := f.workspace.Plan(ctx, release.Source{Dir: restore})
	if err != nil || restored.SHA256 != pin.SHA256 || restored.IndexSHA256 != pin.IndexSHA256 ||
		siteFingerprint(t, f.base) != base || siteFingerprint(t, filepath.Dir(dst)) != sealed {
		t.Fatal("pin mismatch or unexpected write after backup")
	}
	f.call(t, f.args(true), review, 0)
}

func TestSiteBackupRefusals(t *testing.T) {
	ctx := context.Background()
	f := newBoundSite(t)
	review := f.call(t, f.args(false), "", 0)
	args, dst := newBackupRequest(t, f)
	old := siteFingerprint(t, filepath.Dir(dst))
	for _, bad := range [][]string{
		args[:len(args)-2], append(slices.Clone(args), "--output", dst),
		replaceFlag(args, "--review", "file"), replaceFlag(args, "--output", "-"),
		replaceFlag(args, "--output", dst+"/."), replaceFlag(args, "--output", "/tmp/site.tar.gz"),
		append(f.args(true), "--output", dst), append(f.args(false), "--output", dst),
	} {
		f.call(t, bad, review, 2)
	}
	for _, broken := range []string{"", review + review, strings.Replace(review, "shop.example.test", "other.test", 1)} {
		f.call(t, args, broken, 1)
	}
	for _, flag := range []string{"--root", "--static-root"} {
		lock, err := os.Open(args[slices.Index(args, flag)+1])
		if err != nil {
			t.Fatal(err)
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			t.Fatal("cannot establish contention")
		}
		f.call(t, args, review, 1)
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if runSiteBinding(cancelled, args, strings.NewReader(review), io.Discard, io.Discard) != 1 {
		t.Fatal("cancelled publication")
	}
	// A release switch and an ordinary rollback invalidate the old seal
	// even when all ten explicit pins have become equal again.
	first := f.selected
	f.publish(t, "PRIVATE second")
	f.call(t, args, review, 1)
	if _, err := f.workspace.Rollback(ctx, f.selected.Current, first.Current); err != nil {
		t.Fatal(err)
	}
	f.selected = first
	f.call(t, args, review, 1)
	next := f.call(t, f.args(false), "", 0)
	changed := demoCommand(t, "edit", f.root, "--expect", f.pin, "--", "project", "rename", "shop", "Revised", "--team", "east")
	f.call(t, args, next, 1)
	if demoCommand(t, "rollback", f.root, "--expect", changed, "--to", f.pin) != f.pin {
		t.Fatal("rollback failed")
	}
	f.call(t, args, next, 1)
	if siteFingerprint(t, filepath.Dir(dst)) != old {
		t.Fatal("side effects on refusal")
	}
	fresh := f.call(t, f.args(false), "", 0)
	var errs bytes.Buffer
	if runSiteBinding(ctx, args, strings.NewReader(fresh), shortSiteWriter{}, &errs) != 1 ||
		!strings.Contains(errs.String(), "Archive created") || strings.Contains(errs.String(), dst) {
		t.Fatal("ambiguous report failure")
	}
	if _, err := os.Lstat(dst); err != nil {
		t.Fatal("committed archive lost")
	}
	f.call(t, args, fresh, 1)
}

func TestSiteBackupUnsupportedLayout(t *testing.T) {
	for _, unsupported := range []string{"empty-directory", "package.json", "A B.txt"} {
		t.Run(unsupported, func(t *testing.T) {
			f := newBoundSite(t)
			ctx := context.Background()
			src := release.Source{Dir: filepath.Join(f.base, "PRIVATE source")}
			extra := filepath.Join(src.Dir, unsupported)
			var err error
			if unsupported == "empty-directory" {
				err = os.Mkdir(extra, 0700)
			} else {
				err = os.WriteFile(extra, []byte("{}"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			pin, err := f.workspace.Plan(ctx, src)
			if err != nil {
				t.Fatal(err)
			}
			f.selected, err = f.workspace.Publish(ctx, src, pin)
			if err != nil {
				t.Fatal(err)
			}
			review := f.call(t, f.args(false), "", 0)
			f.call(t, f.args(true), review, 0)
			args, dst := newBackupRequest(t, f)
			f.call(t, args, review, 1)
			if entries, err := os.ReadDir(filepath.Dir(dst)); err != nil || len(entries) != 0 {
				t.Fatal("incomplete backup left behind")
			}
		})
	}
}
