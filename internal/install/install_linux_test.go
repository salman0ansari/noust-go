// SPDX-License-Identifier: AGPL-3.0-or-later

package install

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refuse(t *testing.T, req Request) {
	t.Helper()
	if err := Apply(req); err == nil {
		t.Fatalf("accepted %s unexpectedly", req.Action)
	}
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	check(t, err)
	return data
}

func private(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("run as an ordinary user")
	}
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	return dir
}

// Compile tiny inert binaries with the command's package identity. They are
// fixtures, not evidence of runtime parity; no candidate is executed here.
func payloads(t *testing.T, lab string) (Request, Request) {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(lab, "go.mod"), []byte("module github.com/salman0ansari/noust-go\n\ngo 1.23\n"), 0600))
	dir := filepath.Join(lab, "cmd", "noust-go")
	check(t, os.MkdirAll(dir, 0700))
	build := func(name string) Request {
		source := "package main\nfunc main(){panic(" + fmt.Sprintf("%q", name) + ")}\n"
		check(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0600))
		file := filepath.Join(lab, name)
		command := exec.Command("go", "build", "-p=1", "-buildvcs=false", "-trimpath", "-o", file, "./cmd/noust-go")
		command.Dir = lab
		command.Env = append(os.Environ(), "GOFLAGS=", "CGO_ENABLED=1", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build fixture: %v: %s", err, out)
		}
		return Request{Action: "install", Prefix: filepath.Join(lab, "private install"), Binary: file, SHA256: digest(read(t, file))}
	}
	first, next := build("first"), build("next")
	next.Action, next.Expect = "upgrade", first.SHA256
	return first, next
}

func assertActive(t *testing.T, r Request) {
	t.Helper()
	check(t, Apply(Request{Action: "verify", Prefix: r.Prefix, SHA256: r.SHA256}))
	link, err := os.Readlink(filepath.Join(r.Prefix, "bin"))
	check(t, err)
	if link != r.SHA256 {
		t.Fatalf("wrong active version: %s", link)
	}
	for path, mode := range map[string]os.FileMode{
		"": os.ModeDir | 0700, marker: 0400, link: os.ModeDir | 0700,
		filepath.Join(link, binary): 0500, filepath.Join(link, receipt): 0400,
	} {
		info, err := os.Lstat(filepath.Join(r.Prefix, path))
		check(t, err)
		if info.Mode() != mode || stat(info).Uid != uint32(os.Geteuid()) {
			t.Fatalf("wrong ownership or mode: %s", path)
		}
	}
	if !bytes.Equal(read(t, filepath.Join(r.Prefix, "bin", binary)), read(t, r.Binary)) {
		t.Fatal("installed bytes differ")
	}
}

func TestLifecycle(t *testing.T) {
	lab := private(t)
	first, next := payloads(t, lab)
	t.Setenv("PATH", "")
	stopped := errors.New("stop before publication")
	stop := func() error { return stopped }
	if !errors.Is(apply(first, stop), stopped) {
		t.Fatal("did not reach initial publish")
	}
	if _, err := os.Lstat(first.Prefix); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial prefix")
	}
	if err := apply(first, func() error { return os.Mkdir(first.Prefix, 0700) }); !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("no-replace raced: %v", err)
	}
	info, err := os.ReadDir(first.Prefix)
	check(t, err)
	if len(info) != 0 {
		t.Fatal("changed racing empty directory")
	}
	check(t, os.Remove(first.Prefix))
	check(t, Apply(first))
	assertActive(t, first)
	refuse(t, first)
	wrong := next
	wrong.Expect = next.SHA256
	refuse(t, wrong)
	wrong = next
	wrong.Binary = first.Binary
	refuse(t, wrong)
	wrong = Request{Action: "rollback", Prefix: first.Prefix, Expect: first.SHA256, SHA256: next.SHA256}
	refuse(t, wrong)
	if !errors.Is(apply(next, stop), stopped) {
		t.Fatal("did not reach upgrade switch")
	}
	assertActive(t, first)
	check(t, Apply(next))
	assertActive(t, next)
	back := Request{Action: "rollback", Prefix: first.Prefix, Expect: next.SHA256, SHA256: first.SHA256}
	wrong = back
	wrong.Expect = strings.Repeat("a", 64)
	refuse(t, wrong)
	if !errors.Is(apply(back, stop), stopped) {
		t.Fatal("did not reach rollback switch")
	}
	assertActive(t, next)
	check(t, Apply(back))
	check(t, Apply(back)) // same completed rollback: no second switch
	assertActive(t, first)
	check(t, Apply(next))
	assertActive(t, next)
	// Every known version is verified, including inactive rollback material.
	inactive := filepath.Join(first.Prefix, first.SHA256, binary)
	check(t, os.Chmod(inactive, 0700))
	check(t, os.WriteFile(inactive, []byte("changed"), 0700))
	check(t, os.Chmod(inactive, 0500))
	refuse(t, back)
	refuse(t, Request{Action: "verify", Prefix: next.Prefix, SHA256: next.SHA256})
	if digest(read(t, filepath.Join(first.Prefix, "bin", binary))) != next.SHA256 {
		t.Fatal("bad rollback changed current")
	}
}

func TestPrefixAndFileGuards(t *testing.T) {
	lab := private(t)
	first, next := payloads(t, lab)
	t.Setenv("PATH", "")
	prefix := first.Prefix
	check(t, os.Mkdir(prefix, 0700))
	refuse(t, first) // even an empty directory is not ours
	check(t, os.Remove(prefix))
	check(t, os.Symlink(first.Binary, prefix))
	refuse(t, first)
	check(t, os.Remove(prefix))
	check(t, os.Chmod(lab, 0755))
	refuse(t, first)
	check(t, os.Chmod(lab, 0700))
	alias := filepath.Join(lab, "alias")
	check(t, os.Symlink(lab, alias))
	bad := first
	bad.Prefix = filepath.Join(alias, "elsewhere")
	refuse(t, bad)
	bad = first
	bad.Binary = filepath.Join(alias, filepath.Base(first.Binary))
	refuse(t, bad)
	bad.Binary = filepath.Join(lab, "source")
	check(t, os.Symlink(first.Binary, bad.Binary))
	refuse(t, bad)
	check(t, os.Remove(bad.Binary))
	check(t, syscall.Mkfifo(bad.Binary, 0600))
	refuse(t, bad)
	check(t, os.Remove(bad.Binary))
	check(t, os.Link(first.Binary, bad.Binary))
	refuse(t, first)
	check(t, os.Remove(bad.Binary))
	check(t, os.Chmod(first.Binary, 0777))
	refuse(t, first)
	check(t, os.Chmod(first.Binary, 0700))
	// A correctly pinned shell script is not the Go command.
	check(t, os.WriteFile(bad.Binary, []byte("#!/bin/sh\nexit 1\n"), 0700))
	bad.SHA256 = digest(read(t, bad.Binary))
	refuse(t, bad)
	parent, err := os.Open(lab)
	check(t, err)
	check(t, syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	refuse(t, first)
	check(t, parent.Close())
	check(t, Apply(first))
	assertActive(t, first)
	bad = first
	bad.Prefix = filepath.Join(prefix, "unexpected")
	refuse(t, bad)
	unknown := filepath.Join(prefix, "other")
	check(t, os.WriteFile(unknown, []byte("keep"), 0600))
	refuse(t, next)
	if string(read(t, unknown)) != "keep" {
		t.Fatal("modified unmanaged file")
	}
	check(t, os.Remove(unknown))
	bad = next
	bad.Prefix = filepath.Join(lab, "renamed")
	check(t, os.Rename(prefix, bad.Prefix))
	refuse(t, bad)
	check(t, os.Rename(bad.Prefix, prefix))
	current := filepath.Join(prefix, "bin")
	check(t, os.Remove(current))
	check(t, os.Symlink("../first", current))
	refuse(t, next)
	check(t, os.Remove(current))
	check(t, os.Symlink(first.SHA256, current))
	assertActive(t, first)
	proof := filepath.Join(prefix, first.SHA256, receipt)
	check(t, os.Chmod(proof, 0600))
	refuse(t, next)
	check(t, os.WriteFile(proof, []byte(first.SHA256), 0600))
	check(t, os.Chmod(proof, 0400))
	refuse(t, next)
	if digest(read(t, first.Binary)) != first.SHA256 {
		t.Fatal("changed input")
	}
}

func TestRefuseInvalidRequests(t *testing.T) {
	r := Request{Action: "verify", Prefix: "/unused", SHA256: strings.Repeat("b", 64)}
	if !r.valid() {
		t.Fatal("valid request")
	}
	for _, p := range []string{"", "/", "/a/../b", "x", "/a/", "/a\x00b"} {
		bad := r
		bad.Prefix = p
		if bad.valid() {
			t.Errorf("accepted prefix %q", p)
		}
	}
	for _, s := range []string{"", strings.ToUpper(r.SHA256), r.SHA256 + "a", strings.Repeat("z", 64)} {
		bad := r
		bad.SHA256 = s
		if bad.valid() {
			t.Errorf("accepted digest %q", s)
		}
	}
	if os.Geteuid() == 0 && Apply(r) == nil {
		t.Fatal("accepted root")
	}
}
