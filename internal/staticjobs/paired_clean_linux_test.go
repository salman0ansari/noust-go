// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
)

func TestOpenPairedCleanLeavesPendingUntilExplicitRecovery(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary private fixture")
	}
	base := t.TempDir()
	must(t, os.Chmod(base, 0700))
	f := pairedTestFixture(base, "clean")
	must(t, InitPaired(bg, f))
	s, err := OpenPairedClean(bg, f)
	must(t, err)
	a := pairedTestStage(t, s, base, "clean", pairedTestArtifacts(t)["alpha"])
	const id = "acb10001"
	pairedSubmit(t, s, f, id, a)
	before, err := s.Get(bg, id)
	must(t, err)
	must(t, s.Close())
	disk := pairedDisk(t, f)
	clean, err := OpenPairedClean(bg, f)
	if clean != nil || !errors.Is(err, ErrReconcile) {
		t.Fatal("clean-open adopted unresolved work", err)
	}
	if !reflect.DeepEqual(disk, pairedDisk(t, f)) {
		t.Fatal("clean-open mutated paired state")
	}
	recovered, err := OpenPaired(bg, f)
	must(t, err)
	defer recovered.Close()
	after, err := recovered.Get(bg, id)
	must(t, err)
	if before.Status != jobqueue.Pending || after.Status != jobqueue.Failed || !after.Interrupted || after.StartedAt != nil ||
		after.FinishedAt == nil || after.Request != before.Request || !before.CreatedAt.Equal(after.CreatedAt) {
		t.Fatal("explicit recovery did not settle exactly the orphan")
	}
	pairedLink(t, f, "")
}
