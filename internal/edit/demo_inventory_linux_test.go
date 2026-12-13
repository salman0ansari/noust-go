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
