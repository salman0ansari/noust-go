// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func siteFixture(t *testing.T) (DemoPin, StaticIdentity, string) {
	t.Helper()
	root := demoDir(t)
	peer := filepath.Join(filepath.Dir(root), "release")
	must(t, os.Mkdir(peer, 0700))
	seed := staticStart(t, root)
	app := StaticIdentity{Domain: "shop.example.test", Team: "east", Project: "shop", Environment: "production"}
	selected := demoEdit(t, root, 0, seed.SHA, appArgs(app.Domain, app.Team, app.Project, app.Environment)...)
	return DemoPin{root, selected.SHA}, app, peer
}

func TestSiteLeaseSelection(t *testing.T) {
	ctx := context.Background()
	p, app, peer := siteFixture(t)
	read := func() string {
		t.Helper()
		var identity string
		must(t, p.WithStaticOwner(ctx, app, peer, func(id string) error {
			if !digest(id) || id == p.SHA256 {
				t.Fatal("missing private selection identity")
			}
			identity = id
			if _, err := p.StaticOwners(ctx); !errors.Is(err, errLocked) {
				t.Fatal("owner lock not held")
			}
			demoEdit(t, p.Root, 1, p.SHA256, "project", "rename", "shop", "New name", "--team", "east")
			return nil
		}))
		return identity
	}
	before := read()
	if read() != before {
		t.Fatal("read changed identity")
	}
	denied := errors.New("declined release")
	if err := p.WithStaticOwner(ctx, app, peer, func(string) error { return denied }); !errors.Is(err, denied) {
		t.Fatal("ignored callback failure")
	}
	if err := p.WithStaticOwner(ctx, app, peer, nil); err == nil {
		t.Fatal("missing proof accepted")
	}
	expired, cancel := context.WithCancel(ctx)
	if err := p.WithStaticOwner(expired, app, peer, func(string) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	later := demoEdit(t, p.Root, 0, p.SHA256, "project", "rename", "shop", "Changed", "--team", "east")
	if err := p.WithStaticOwner(ctx, app, peer, func(string) error { t.Fatal("used retained backup"); return nil }); !errors.Is(err, errPin) {
		t.Fatal(err)
	}
	rolled := demoRun(t, p.Root, 0, "rollback", "--expect", later.SHA, "--to", p.SHA256)
	if rolled.SHA != p.SHA256 || read() == before {
		t.Fatal("normal rollback must require a fresh review")
	}
}

func TestSiteLeaseRefusals(t *testing.T) {
	ctx := context.Background()
	p, app, peer := siteFixture(t)
	refuse := func(pin DemoPin, owner StaticIdentity, root string) {
		t.Helper()
		if err := pin.WithStaticOwner(ctx, owner, root, func(string) error { t.Fatal("called release check"); return nil }); err == nil {
			t.Fatal("invalid proof accepted")
		}
	}
	for _, root := range []string{"", p.Root, filepath.Dir(p.Root), filepath.Join(p.Root, "state"), peer + "/.", peer + "/missing"} {
		refuse(p, app, root)
	}
	dir, err := os.Lstat(p.Root)
	must(t, err)
	if disjoint(p.Root, dir) || disjoint(filepath.Join(p.Root, "backups"), dir) || !disjoint(peer, dir) {
		t.Fatal("overlapping inode check")
	}
	alias := filepath.Join(filepath.Dir(peer), "alias")
	must(t, os.Symlink(peer, alias))
	refuse(p, app, alias)
	refuse(DemoPin{}, app, peer)
	refuse(p, StaticIdentity{}, peer)
	wrong := app
	wrong.Team = "default"
	refuse(p, wrong, peer)
	wrong = app
	wrong.Domain = "missing.test"
	refuse(p, wrong, peer)
	first := demoDir(t)
	v1 := demoRun(t, first, 0, "demo")
	refuse(DemoPin{first, v1.SHA}, app, peer)
	imported := fixture(t, "")
	item := imported.init(t, 0)
	refuse(DemoPin{imported.root, item.SHA}, app, peer)
	lock, err := locked(p.Root)
	must(t, err)
	refuse(p, app, peer)
	must(t, lock.Close())
	must(t, os.Chmod(peer, 0755))
	refuse(p, app, peer)
}

func TestSiteLeaseRejectsChanges(t *testing.T) {
	ctx := context.Background()
	for _, which := range []string{"inventory", "release", "backup"} {
		t.Run(which, func(t *testing.T) {
			p, app, peer := siteFixture(t)
			called := false
			err := p.WithStaticOwner(ctx, app, peer, func(string) error {
				called = true
				switch which {
				case "backup":
					w := newWorkspace(p.Root)
					must(t, w.read(ctx))
					must(t, os.Rename(w.files[w.original], filepath.Join(filepath.Dir(p.Root), "removed")))
				default:
					victim := peer
					if which == "inventory" {
						victim = p.Root
					}
					must(t, os.Rename(victim, victim+"-old"))
					must(t, os.Mkdir(victim, 0700))
				}
				return nil
			})
			if !called || err == nil {
				t.Fatal("accepted a changed generation")
			}
		})
	}
}
