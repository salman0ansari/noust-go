// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
)

func protectedTestParent(t *testing.T) string {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("protected identity fixtures require an ordinary owner")
	}
	root, err := os.MkdirTemp("/tmp", "noust-protected-identity-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func protectedTestFixture(parent, label string) Fixture {
	return Fixture{
		Ledger:    filepath.Join(parent, label+"-ledger"),
		Workspace: release.PrivateWorkspace{Root: filepath.Join(parent, label+"-workspace")},
		Owner:     jobqueue.Owner{ProjectID: 7, EnvironmentID: 12},
		Domain:    label + ".example.test",
	}
}

func TestProtectedIdentityCannotOpenAsLegacyOrActivate(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	a, b, old := protectedTestFixture(parent, "alpha"), protectedTestFixture(parent, "bravo"), protectedTestFixture(parent, "legacy")
	must(t, InitProtected(ctx, a))
	must(t, InitProtected(ctx, b))
	must(t, InitPaired(ctx, old))
	legacy, err := OpenPairedClean(ctx, old)
	must(t, err)
	must(t, legacy.Close())

	before := pairedDisk(t, a, b, old)
	for _, f := range []Fixture{a, b} {
		seen, err := ValidateProtected(ctx, f)
		must(t, err)
		if seen != (ProtectedIdentity{Revision: 1}) {
			t.Fatal("unexpected initial protected identity")
		}
	}
	ledgerMarker, err := os.ReadFile(filepath.Join(a.Ledger, ".noust-static-job-lab-v2"))
	must(t, err)
	releaseMarker, err := os.ReadFile(filepath.Join(a.Workspace.Root, ".noust-go-static-pair-v2"))
	must(t, err)
	db, err := os.ReadFile(filepath.Join(a.Ledger, "static-jobs.sqlite3"))
	must(t, err)
	if !bytes.HasPrefix(ledgerMarker, []byte("NJQ3 identity-only ")) || !bytes.HasPrefix(releaseMarker, []byte("NRP3 identity-only ")) ||
		len(releaseMarker) == 65 || len(db) < 100 || binary.BigEndian.Uint32(db[60:64]) != 3 || string(db[68:72]) != "NJQ3" {
		t.Fatal("old reserved basenames must contain an incompatible protected identity")
	}
	if q, err := jobqueue.Open(ctx, a.Ledger, a.Owner); err != jobqueue.ErrLab {
		if q != nil {
			_ = q.Close()
		}
		t.Fatal("legacy standalone queue accepted protected identity")
	}
	if q, err := jobqueue.OpenPaired(ctx, a.Ledger, a.Owner, a.Domain); err != jobqueue.ErrLab {
		if q != nil {
			_ = q.Close()
		}
		t.Fatal("legacy paired queue reached a protected ledger")
	}
	for _, open := range []func(context.Context, Fixture) (*Session, error){Open, OpenPaired, OpenPairedClean} {
		if legacy, err := open(ctx, a); err == nil {
			_ = legacy.Close()
			t.Fatal("a legacy job session accepted protected roots")
		}
	}
	held, err := jobqueue.OpenProtectedIdentity(ctx, a.Ledger, a.Owner, a.Domain)
	must(t, err)
	p, tag := held.Identity()
	must(t, held.Close())
	if legacy, err := a.Workspace.OpenPair(ctx, release.Pair{Generation: p.Generation, Scope: protectedScope(a),
		Workspace: p.Workspace, Ledger: tag}, true); err == nil {
		legacy.Close()
		t.Fatal("the v2 release opener accepted a protected workspace even with its exact identity")
	}
	if _, err := a.Workspace.Inspect(ctx); err == nil {
		t.Fatal("standalone release opener accepted protected workspace")
	}
	if _, err := a.Workspace.Recover(ctx); err == nil {
		t.Fatal("standalone recovery accepted protected workspace")
	}
	if err := (release.PrivateWorkspace{Root: filepath.Join(a.Workspace.Root, "nested")}).Init(ctx); err == nil {
		t.Fatal("old release ancestor guard no longer sees the marker")
	}
	if q, err := jobqueue.Init(ctx, filepath.Join(a.Ledger, "nested"), a.Owner, jobqueue.Limits{}); err == nil {
		_ = q.Close()
		t.Fatal("old job queue ancestor guard no longer sees the marker")
	}
	swapped, wrongOwner, wrongDomain := a, a, a
	swapped.Workspace = b.Workspace
	wrongOwner.Owner.ProjectID++
	wrongDomain.Domain = b.Domain
	for _, f := range []Fixture{old, swapped, wrongOwner, wrongDomain} {
		if _, err := ValidateProtected(ctx, f); err == nil {
			t.Fatal("a protected identity admitted a legacy or mismatched peer")
		}
	}
	if err := InitProtected(ctx, a); err == nil || InitProtected(ctx, old) == nil {
		t.Fatal("initializer attempted adoption")
	}
	if !reflect.DeepEqual(before, pairedDisk(t, a, b, old)) {
		t.Fatal("read-only verification or refusal changed a fixture")
	}
}

func TestProtectedIdentityRefusesUnexpectedEntries(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	for _, tc := range []struct {
		label, entry string
		ledger       bool
	}{
		{"journal", "static-jobs.sqlite3-journal", true},
		{"switch", ".switch-journal", false},
		{"release", "releases/20000101-000000-nogit", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			f := protectedTestFixture(parent, tc.label)
			must(t, InitProtected(ctx, f))
			root := f.Workspace.Root
			if tc.ledger {
				root = f.Ledger
			}
			must(t, os.WriteFile(filepath.Join(root, tc.entry), []byte("synthetic refusal fixture"), 0600))
			before := pairedDisk(t, f)
			if _, err := ValidateProtected(ctx, f); err == nil {
				t.Fatal("unexpected sidecar, switch or release was accepted")
			}
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("protected validator cleaned or modified an unexpected entry")
			}
		})
	}
}

// The direct-parent cases use untouched valid legacy and protected stores.
// For ancestors of a queue an inert private child is deliberately installed
// first: tree observations must show the rejected request added nothing.
func TestProtectedPreflightRefusesBothManagedParentFamiliesBeforeWrite(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	v1, v2, v3 := protectedTestFixture(parent, "vone"), protectedTestFixture(parent, "vtwo"), protectedTestFixture(parent, "vthree")
	q, err := jobqueue.Init(ctx, v1.Ledger, v1.Owner, jobqueue.Limits{})
	must(t, err)
	must(t, q.Close())
	must(t, v1.Workspace.Init(ctx))
	must(t, InitPaired(ctx, v2))
	must(t, InitProtected(ctx, v3))
	deny := func(t *testing.T, root string) {
		t.Helper()
		out := protectedTestFixture(root, "new")
		one := strings.Repeat("a", 64)
		if err := InitProtected(ctx, out); err == nil {
			t.Fatal("coordinator accepted a managed parent")
		}
		if _, err := out.Workspace.SeedProtectedPair(ctx, release.Pair{Generation: one, Scope: one}); err == nil {
			t.Fatal("standalone workspace seed accepted a managed parent")
		}
		if q, err := jobqueue.InitProtectedIdentity(ctx, out.Ledger, out.Owner, jobqueue.PairIdentity{Generation: one, Workspace: one, Domain: out.Domain}); err == nil {
			_ = q.Close()
			t.Fatal("standalone ledger init accepted a managed parent")
		}
		for _, path := range []string{out.Ledger, out.Workspace.Root} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("preflight created a managed descendant")
			}
		}
	}
	for _, f := range []Fixture{v1, v2, v3} {
		t.Run(f.Domain, func(t *testing.T) {
			before := pairedDisk(t, f)
			deny(t, f.Ledger)
			deny(t, f.Workspace.Root)
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("direct refusal changed the intact fixture")
			}
			desc := filepath.Join(f.Ledger, "deliberate-synthetic-child")
			must(t, os.Mkdir(desc, 0700))
			before = pairedDisk(t, f)
			deny(t, desc)
			deny(t, filepath.Join(f.Workspace.Root, "releases"))
			if !reflect.DeepEqual(before, pairedDisk(t, f)) {
				t.Fatal("ancestor refusal changed the fixture")
			}
		})
	}
}

func TestProtectedPreflightChecksBothTargetsAndAliases(t *testing.T) {
	ctx := context.Background()
	parent := protectedTestParent(t)
	for _, name := range []string{"bad\nname", ".noust-static-job-lab-v2", strings.Repeat("a", 256)} {
		for _, ledger := range []bool{false, true} {
			f := protectedTestFixture(parent, "proposed")
			if ledger {
				f.Ledger = filepath.Join(parent, name)
			} else {
				f.Workspace.Root = filepath.Join(parent, name)
			}
			if err := InitProtected(ctx, f); err == nil {
				t.Fatal("invalid prospective leaf was accepted")
			}
			entries, err := os.ReadDir(parent)
			must(t, err)
			if len(entries) != 0 {
				t.Fatal("invalid prospective leaf left a partial pair")
			}
		}
	}
	real, alias := filepath.Join(parent, "real"), filepath.Join(parent, "alias")
	must(t, os.Mkdir(real, 0700))
	must(t, os.Symlink(real, alias))
	if err := InitProtected(ctx, protectedTestFixture(alias, "proposed")); err == nil {
		t.Fatal("symlink ancestor was followed")
	}
	entries, err := os.ReadDir(real)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("symlink refusal mutated the alias target")
	}
	f := protectedTestFixture(real, "proposed")
	must(t, os.Symlink("absent", f.Ledger))
	if err := InitProtected(ctx, f); err == nil {
		t.Fatal("dangling prospective target was followed")
	}
	dest, err := os.Readlink(f.Ledger)
	must(t, err)
	entries, err = os.ReadDir(real)
	must(t, err)
	if dest != "absent" || len(entries) != 1 {
		t.Fatal("dangling-target refusal changed the parent")
	}
}
