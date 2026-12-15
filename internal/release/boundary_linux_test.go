// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestStrictCLI(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := Run(context.Background(), []string{"--help"}, &out, &stderr); code != 0 || !strings.HasPrefix(out.String(), Usage) {
		t.Fatalf("usage: %d %s", code, stderr.String())
	}
	for _, args := range [][]string{
		{"deploy", "--root", "/unused"},
		{"status", "--root", "/unused", "--root=/other"},
		{"status", "--root=/unused", "extra"},
		{"stage", "--root=/unused", "--source=/other"},
		{"plan", "--root=/unused", "--source=/other", "--commit=../bad"},
		{"activate", "--root=/unused", "--id=../bad"},
		{"activate", "--root=/unused", "--id=20261111-010101-abcdef1", "--url=ignored"},
		{"rollback", "--root=/unused", "--id="},
		{"verify", "--root=/unused"},
		{"init"},
	} {
		invoke(t, 2, args...)
	}
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := Run(ctx, []string{"plan", "--root", f.root, "--source", f.source}, &out, &stderr); code != 1 {
		t.Fatal("cancelled plan succeeded")
	}
}

func TestPathsAndPrivateModes(t *testing.T) {
	f := newFixture(t)
	base := filepath.Dir(f.root)
	alias := filepath.Join(base, "alias")
	must(t, os.Symlink(base, alias))
	invoke(t, 1, "init", "--root", filepath.Join(alias, "other"))
	invoke(t, 1, "init", "--root", filepath.Join(f.root, "releases", "nested"))
	invoke(t, 1, "status", "--root", filepath.Join(alias, "app"))
	invoke(t, 1, "status", "--root", f.source)
	for _, src := range []string{f.root, filepath.Join(f.root, "releases"), base, filepath.Join(alias, "dist"), "/", "relative", base + "/../dist", f.source + "/"} {
		f.run(t, 1, "plan", "--source", src)
	}
	for _, pair := range []struct {
		name string
		mode os.FileMode
	}{
		{"", 0700}, {"releases", 0700}, {"served", 0700}, {marker, 0600},
	} {
		path := filepath.Join(f.root, pair.name)
		fi, err := os.Lstat(path)
		must(t, err)
		if fi.Mode().Perm() != pair.mode {
			t.Fatalf("%q has %o", pair.name, fi.Mode().Perm())
		}
		must(t, os.Chmod(path, pair.mode|0040))
		f.run(t, 1, "status")
		must(t, os.Chmod(path, pair.mode))
		f.run(t, 0, "status")
	}
}

func TestRejectNonStaticSources(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(f fixture, path string) error
	}{
		{"leaf symlink", func(f fixture, path string) error { return os.Symlink(filepath.Join(f.source, "index.html"), path) }},
		{"directory symlink", func(f fixture, path string) error { return os.Symlink(f.root, path) }},
		{"hardlink", func(f fixture, path string) error { return os.Link(filepath.Join(f.source, "index.html"), path) }},
		{"fifo", func(f fixture, path string) error { return syscall.Mkfifo(path, 0600) }},
		{"hidden", func(f fixture, path string) error { return os.WriteFile(filepath.Join(f.source, ".env"), nil, 0600) }},
		{"executable", func(f fixture, path string) error { return os.Chmod(filepath.Join(f.source, "index.html"), 0700) }},
		{"insecure directory", func(f fixture, path string) error { return os.Chmod(f.source, 0777) }},
		{"insecure file", func(f fixture, path string) error { return os.Chmod(filepath.Join(f.source, "index.html"), 0666) }},
		{"missing index", func(f fixture, path string) error { return os.Rename(filepath.Join(f.source, "index.html"), path) }},
		{"empty index", func(f fixture, path string) error { return os.Truncate(filepath.Join(f.source, "index.html"), 0) }},
		{"too large", func(f fixture, path string) error {
			return os.Truncate(filepath.Join(f.source, "index.html"), maxFile+1)
		}},
		{"too deep", func(f fixture, path string) error { return os.MkdirAll(path+strings.Repeat("/d", maxDepth), 0700) }},
		{"too many", func(f fixture, path string) error {
			for i := 0; i < maxEntries; i++ {
				if err := os.WriteFile(fmt.Sprintf("%s-%d", path, i), nil, 0600); err != nil {
					return err
				}
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			pin := f.plan(t).SHA256
			must(t, tc.edit(f, filepath.Join(f.source, "extra")))
			f.run(t, 1, "plan", "--source", f.source)
			f.run(t, 1, "stage", "--source", f.source, "--sha256", pin)
			f.active(t, "")
			if len(f.status(t).Releases) > 0 {
				t.Fatal("bad release survived")
			}
		})
	}
}

func TestCorruptReceiptOrCheckpointBlocksSwitches(t *testing.T) {
	for _, kind := range []string{"receipt", "checkpoint", "root marker", "release symlink", "hardlinked artifact", "private mode"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			first := f.stage(t, "one")
			second := f.stage(t, "two")
			f.run(t, 0, "activate", "--id", first)
			f.run(t, 0, "activate", "--id", second)
			old := filepath.Join(f.root, "releases", first)
			switch kind {
			case "receipt":
				receipt, err := os.ReadFile(filepath.Join(f.root, "served", second))
				must(t, err)
				must(t, os.WriteFile(filepath.Join(f.root, "served", first), receipt, 0600))
			case "checkpoint":
				must(t, os.WriteFile(filepath.Join(old, checkpoint), []byte(strings.Repeat("x", 300)), 0600))
			case "root marker":
				must(t, os.WriteFile(filepath.Join(f.root, marker), []byte(strings.Repeat("a", 64)+"\n"), 0600))
			case "release symlink":
				outside := filepath.Join(f.source, "moved")
				must(t, os.Rename(old, outside))
				must(t, os.Symlink(outside, old))
			case "hardlinked artifact":
				must(t, os.Link(filepath.Join(old, "index.html"), filepath.Join(f.source, "other")))
			case "private mode":
				must(t, os.Chmod(filepath.Join(old, "index.html"), 0644))
			}
			f.run(t, 1, "rollback", "--id", first)
			link, err := os.Readlink(filepath.Join(f.root, "current"))
			must(t, err)
			if link != "releases/"+second {
				t.Fatalf("current changed to %q", link)
			}
		})
	}
}

func TestRefuseForeignCurrent(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t, "one")
	path := filepath.Join(f.root, "current")
	must(t, os.WriteFile(path, []byte("untouched"), 0600))
	f.run(t, 1, "activate", "--id", id)
	content, err := os.ReadFile(path)
	must(t, err)
	if string(content) != "untouched" {
		t.Fatal("foreign file replaced")
	}
	must(t, os.Remove(path))
	for _, target := range []string{f.source, "../dist", "releases/" + id, "releases/20261213-123000-nogit"} {
		must(t, os.Symlink(target, path))
		f.run(t, 1, "activate", "--id", id)
		actual, err := os.Readlink(path)
		must(t, err)
		if actual != target {
			t.Fatal("foreign link replaced")
		}
		must(t, os.Remove(path))
	}
}
