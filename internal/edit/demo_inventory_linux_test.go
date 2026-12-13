// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDemoInventoryBoundaries(t *testing.T) {
	ctx := context.Background()
	reject := func(p DemoPin) {
		t.Helper()
		result, err := p.Owners(ctx)
		if err == nil || result.Teams != nil || result.Projects != nil {
			t.Fatal("returned partial or unverified inventory")
		}
	}
	imported := fixture(t, "")
	in := imported.init(t, 0)
	if _, err := (DemoPin{imported.root, in.SHA}).Owners(ctx); !errors.Is(err, errDemo) {
		t.Fatal(err)
	}
	root := demoDir(t)
	first := demoRun(t, root, 0, "demo")
	pin := DemoPin{root, first.SHA}
	reject(DemoPin{})
	reject(DemoPin{root, strings.Repeat("a", 64)})
	reject(DemoPin{root, strings.Repeat("A", 64)})
	otherRoot := demoDir(t)
	other := demoRun(t, otherRoot, 0, "demo")
	reject(DemoPin{otherRoot, first.SHA})
	reject(DemoPin{root, other.SHA})
	alias := filepath.Join(filepath.Dir(root), "alias")
	must(t, os.Symlink(root, alias))
	reject(DemoPin{alias, first.SHA})
	lock, err := locked(root)
	must(t, err)
	if _, err = pin.Owners(ctx); !errors.Is(err, errLocked) {
		t.Fatalf("busy: %v", err)
	}
	must(t, lock.Close())
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := pin.Owners(expired); err == nil {
		t.Fatal("cancelled read succeeded")
	}

	next := demoEdit(t, root, 0, first.SHA, "environment", "create", "QA", "--team", "east", "--project", "shop", "--slug", "qa")
	// A retained backup is not eligible when it isn't selected.
	reject(pin)
	current := DemoPin{root, next.SHA}
	expected := DemoOwners{
		Teams:    map[string]bool{"default": true, "east": true},
		Projects: map[string][]string{"default/default": {"production"}, "default/shop": {"production"}, "east/shop": {"production", "qa"}},
	}
	for i := 0; i < 2; i++ {
		got, err := current.Owners(ctx)
		must(t, err)
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("wrong selected inventory: %+v", got)
		}
		delete(got.Teams, "east")
		got.Projects["east/shop"][0] = "changed"
	}
	w := newWorkspace(root)
	must(t, w.read(ctx))
	// Invalidating even an inactive predecessor must invalidate the read.
	must(t, os.Rename(w.files[first.SHA], filepath.Join(filepath.Dir(root), "removed.db")))
	reject(current)
}

func TestStaticOwnersBoundaries(t *testing.T) {
	ctx := context.Background()
	reject := func(ctx context.Context, p DemoPin, cause error) {
		t.Helper()
		got, err := p.StaticOwners(ctx)
		if err == nil || (cause != nil && !errors.Is(err, cause)) || !reflect.DeepEqual(got, StaticOwners{}) {
			t.Fatalf("accepted or leaked an invalid generation: %v", err)
		}
	}
	imported := fixture(t, "")
	in := imported.init(t, 0)
	reject(ctx, DemoPin{imported.root, in.SHA}, errDemo)
	project := demoDir(t)
	projectSeed := demoRun(t, project, 0, "demo")
	reject(ctx, DemoPin{project, projectSeed.SHA}, errDemo)

	root := demoDir(t)
	first := staticStart(t, root)
	seed := DemoPin{root, first.SHA}
	reject(ctx, DemoPin{}, errDemo)
	reject(ctx, DemoPin{root, strings.Repeat("a", 64)}, errPin)
	if _, err := seed.Owners(ctx); !errors.Is(err, errDemo) {
		t.Fatal("project-only inventory accepted a static marker")
	}
	empty, err := seed.StaticOwners(ctx)
	must(t, err)
	if empty.Applications == nil || len(empty.Applications) != 0 || len(empty.Projects) != 3 {
		t.Fatal("missing owner graph or unknown empty application inventory")
	}
	busy, err := locked(root)
	must(t, err)
	reject(ctx, seed, errLocked)
	must(t, busy.Close())
	expired, cancel := context.WithCancel(ctx)
	cancel()
	reject(expired, seed, errDemo)
	alias := filepath.Join(filepath.Dir(root), "alias")
	must(t, os.Symlink(root, alias))
	reject(ctx, DemoPin{alias, first.SHA}, nil)

	next := demoEdit(t, root, 0, first.SHA, appArgs("east.test", "east", "shop", "production")...)
	active := demoEdit(t, root, 0, next.SHA, appArgs("west.test", "default", "shop", "production")...)
	reject(ctx, seed, errPin)
	reject(ctx, DemoPin{root, next.SHA}, errPin)
	current := DemoPin{root, active.SHA}
	want := []StaticIdentity{
		{Domain: "east.test", Team: "east", Project: "shop", Environment: "production"},
		{Domain: "west.test", Team: "default", Project: "shop", Environment: "production"},
	}
	for i := 0; i < 2; i++ {
		got, err := current.StaticOwners(ctx)
		must(t, err)
		if !reflect.DeepEqual(got.Applications, want) || !reflect.DeepEqual(empty.DemoOwners, got.DemoOwners) {
			t.Fatal("mixed, missing or cached owner chains")
		}
		got.Applications[0].Team = "modified"
		delete(got.Teams, "east")
		got.Projects["default/shop"][0] = "changed"
	}
	w := newWorkspace(root)
	must(t, w.read(ctx))
	must(t, os.Rename(w.files[next.SHA], filepath.Join(filepath.Dir(root), "removed.db")))
	reject(ctx, current, nil)
}
