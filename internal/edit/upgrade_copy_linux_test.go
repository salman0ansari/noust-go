//go:build linux && (amd64 || arm64)

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/state"
	"github.com/salman0ansari/noust-go/internal/upgrade"
)

func upgradeFixtureBytes(t *testing.T) []byte {
	t.Helper()
	return upgradeFixtureFile(t, "../upgrade/testdata/upgrade_copy_v17.db.gz", upgrade.CopyFixtureSHA256)
}

func upgradeFixtureFile(t *testing.T, path, pin string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	b, err := io.ReadAll(io.LimitReader(z, upgrade.MaxSnapshotBytes+1))
	if err != nil || copySHA(b) != pin {
		t.Fatal("fixture bytes disagree with the exact audited source")
	}
	return b
}

func TestUpgradeCopyCLIArguments(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, sample := range [][]string{
		{"--root", "/lab/out", "--from", "/other/snapshot.db", "--sha256", upgrade.CopyFixtureSHA256},
		{"--root", "/lab/snapshot.db", "--from", "/lab/snapshot.db", "--sha256", upgrade.CopyFixtureSHA256},
		{"--root", "/lab/out", "--from", "/lab/snapshot.db", "--sha256", strings.ToUpper(upgrade.CopyFixtureSHA256)},
		{"--root", "/lab/out", "--root", "/lab/again", "--sha256", upgrade.CopyFixtureSHA256},
		{"--root", "/lab/.pending", "--from", "/lab/snapshot.db", "--sha256", upgrade.CopyFixtureSHA256},
		{"--root", "/lab/out", "--from", "/lab/source.db", "--sha256", upgrade.CopyFixtureSHA256},
	} {
		out.Reset()
		errOut.Reset()
		if rc := Run(context.Background(), append([]string{"upgrade-copy"}, sample...), &out, &errOut); rc != 2 ||
			out.Len() != 0 || strings.Contains(errOut.String(), "/lab") {
			t.Fatalf("malformed flags not refused cleanly: rc=%d, out bytes=%d", rc, out.Len())
		}
	}
}

func TestUpgradeCopyPublicationBoundaries(t *testing.T) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		t.Skip("upgrade-copy requires an ordinary account")
	}
	fixture := upgradeFixtureBytes(t)
	ctx := context.Background()
	injected := errors.New("synthetic interruption")
	for _, scenario := range []string{"success", "existing", "prepublish-failure", "target-race", "source-replaced", "postpublish-report-lost"} {
		t.Run(scenario, func(t *testing.T) {
			lab := t.TempDir()
			if err := os.Chmod(lab, 0700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(lab, "snapshot.db")
			root := filepath.Join(lab, "v18")
			competing := []byte("keep unrelated target")
			put := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0400); err != nil {
					t.Fatal(err)
				}
			}
			createCompeting := func() {
				t.Helper()
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				put(filepath.Join(root, "witness"), competing)
			}
			put(source, fixture)
			before, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "existing" {
				createCompeting()
			}
			var phases []string
			got, err := upgradeCopy(ctx, root, source, upgrade.CopyFixtureSHA256, func(phase string) error {
				phases = append(phases, phase)
				switch {
				case scenario == "prepublish-failure" && phase == "prepared":
					return injected
				case scenario == "target-race" && phase == "prepared":
					createCompeting()
				case scenario == "source-replaced" && phase == "prepared":
					if err := os.Rename(source, source+".prior"); err != nil {
						t.Fatal(err)
					}
					put(source, fixture)
				case scenario == "postpublish-report-lost" && phase == "published":
					return injected
				}
				return nil
			})
			prior := source
			if scenario == "source-replaced" {
				prior += ".prior"
			}
			after, statErr := os.Stat(prior)
			sourceBytes, readErr := os.ReadFile(prior)
			if statErr != nil || !same(before, after) || before.Mode() != after.Mode() || readErr != nil ||
				!bytes.Equal(sourceBytes, fixture) || !noSidecars(source) {
				t.Fatal("previous exact source or source sidecar state changed")
			}
			entries, errList := os.ReadDir(lab)
			if errList != nil {
				t.Fatal(errList)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), upgradeStagePrefix) {
					t.Fatal("handled refusal leaked a staging directory")
				}
			}
			switch scenario {
			case "success", "postpublish-report-lost":
				if strings.Join(phases, ",") != "prepared,published" ||
					(scenario == "success" && err != nil) || (scenario != "success" && err != injected) {
					t.Fatalf("unexpected outcome: %v, %v", err, phases)
				}
				dbPath := filepath.Join(root, "state", "noust.db")
				b, err := os.ReadFile(dbPath)
				if err != nil || !noSidecars(dbPath) || !only(root, upgradeCopyMarker, "state") {
					t.Fatal("result is not a closed sealed v18 tree")
				}
				if scenario == "success" {
					if got.Operation != "upgrade-copy" || !got.LocalOnly || got.From != 17 || got.To != 18 ||
						got.SourceSHA256 != upgrade.CopyFixtureSHA256 || got.SHA256 != copySHA(b) {
						t.Fatal("success result did not pin the published copy")
					}
				} else if got != (upgradeCopyReport{}) {
					t.Fatal("lost report emitted success metadata")
				}
				s, err := state.Open(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.GetApp(ctx, upgrade.CopyFixtureDomain); err != nil {
					s.Close()
					t.Fatal(err)
				}
				if s.Close() != nil {
					t.Fatal("could not close independent state reader")
				}
				if _, err := upgradeCopy(ctx, root, source, upgrade.CopyFixtureSHA256, nil); err != errCopyExists {
					t.Fatal("existing sealed copy was adopted or overwritten")
				}
			case "existing", "target-race":
				w, readErr := os.ReadFile(filepath.Join(root, "witness"))
				if err != errCopyExists || got != (upgradeCopyReport{}) || readErr != nil || !bytes.Equal(w, competing) || !only(root, "witness") {
					t.Fatal("existing or racing target was altered")
				}
			default:
				_, statErr := os.Lstat(root)
				want := injected
				if scenario == "source-replaced" {
					want = errPath
				}
				if err != want || got != (upgradeCopyReport{}) || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("refusal published an output or returned the wrong error: %v", err)
				}
			}
		})
	}
}

func TestUpgradeCopyNeverPublishesOrDeletesSubstitutedStageFile(t *testing.T) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		t.Skip("upgrade-copy requires an ordinary account")
	}
	fixture := upgradeFixtureBytes(t)
	for _, which := range []string{"same-byte-database", "unowned-marker-directory"} {
		t.Run(which, func(t *testing.T) {
			lab := t.TempDir()
			if err := os.Chmod(lab, 0700); err != nil {
				t.Fatal(err)
			}
			source, target := filepath.Join(lab, "snapshot.db"), filepath.Join(lab, "v18")
			if err := os.WriteFile(source, fixture, 0400); err != nil {
				t.Fatal(err)
			}
			displaced := filepath.Join(lab, "displaced-verified-file")
			var changed string
			var substituted, former os.FileInfo
			var originalBytes []byte
			result, err := upgradeCopy(context.Background(), target, source, upgrade.CopyFixtureSHA256, func(phase string) error {
				if phase != "prepared" {
					t.Fatal("substituted output reached publication")
				}
				files, err := os.ReadDir(lab)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					if f.IsDir() && strings.HasPrefix(f.Name(), upgradeStagePrefix) {
						changed = filepath.Join(lab, f.Name(), upgradeCopyMarker)
						if which == "same-byte-database" {
							changed = filepath.Join(lab, f.Name(), "state", "noust.db")
						}
						break
					}
				}
				if changed == "" {
					t.Fatal("missing hidden prepared copy")
				}
				former, err = os.Stat(changed)
				if err != nil {
					t.Fatal(err)
				}
				originalBytes, err = os.ReadFile(changed)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(changed, displaced); err != nil {
					t.Fatal(err)
				}
				if which == "same-byte-database" {
					err = os.WriteFile(changed, originalBytes, 0400)
				} else {
					err = os.Mkdir(changed, 0700)
				}
				if err != nil {
					t.Fatal(err)
				}
				substituted, err = os.Lstat(changed)
				if err != nil {
					t.Fatal(err)
				}
				return nil
			})
			if err != errCopyVerify || result != (upgradeCopyReport{}) {
				t.Fatalf("expected sealed-file identity refusal, got %v", err)
			}
			if _, err = os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusal advertised a substituted root")
			}
			found, err := os.Lstat(changed)
			if err != nil || !os.SameFile(found, substituted) || found.Mode() != substituted.Mode() {
				t.Fatal("cleanup touched an entry this operation did not create")
			}
			old, err := os.Lstat(displaced)
			if err != nil || !os.SameFile(old, former) || old.Mode() != former.Mode() {
				t.Fatal("cleanup touched the displaced verified file")
			}
			got, err := os.ReadFile(displaced)
			if err != nil || !bytes.Equal(got, originalBytes) {
				t.Fatal("displaced bytes changed")
			}
			if which == "same-byte-database" {
				got, err = os.ReadFile(changed)
				if err != nil || !bytes.Equal(got, originalBytes) {
					t.Fatal("substituted candidate bytes changed")
				}
			} else if !only(changed) {
				t.Fatal("the foreign empty marker directory was altered")
			}
			got, err = os.ReadFile(source)
			if err != nil || !bytes.Equal(got, fixture) {
				t.Fatal("source changed after substituted-stage refusal")
			}
		})
	}
}

func TestUpgradeCopyV16PublicationBoundaries(t *testing.T) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		t.Skip("upgrade-copy requires an ordinary account")
	}
	fixture := upgradeFixtureFile(t, "../upgrade/testdata/upgrade_copy_v16.db.gz", upgrade.CopyFixtureV16SHA256)
	interrupted := errors.New("synthetic refusal before final publication")
	for _, scenario := range []string{"cross-pin", "sidecar", "prepared-failure", "success"} {
		t.Run(scenario, func(t *testing.T) {
			lab := t.TempDir()
			if err := os.Chmod(lab, 0700); err != nil {
				t.Fatal(err)
			}
			root, source := filepath.Join(lab, "v18"), filepath.Join(lab, "snapshot.db")
			if err := os.WriteFile(source, fixture, 0400); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			pin := upgrade.CopyFixtureV16SHA256
			if scenario == "cross-pin" {
				pin = upgrade.CopyFixtureSHA256
			}
			sidecar := []byte("synthetic sidecar witness")
			if scenario == "sidecar" {
				if err := os.WriteFile(source+"-wal", sidecar, 0400); err != nil {
					t.Fatal(err)
				}
			}
			var phases []string
			got, err := upgradeCopy(context.Background(), root, source, pin, func(phase string) error {
				phases = append(phases, phase)
				if phase == "prepared" {
					names, err := os.ReadDir(lab)
					if err != nil || len(names) != 2 {
						t.Fatal("unexpected sibling appeared before publication")
					}
					stage := ""
					for _, entry := range names {
						if entry.IsDir() && strings.HasPrefix(entry.Name(), upgradeStagePrefix) {
							stage = filepath.Join(lab, entry.Name())
						}
					}
					if stage == "" || !only(stage, upgradeCopyMarker, "state") ||
						!only(filepath.Join(stage, "state"), "noust.db") {
						t.Fatal("an intermediate migration or unexpected file was staged")
					}
					marker, err := os.ReadFile(filepath.Join(stage, upgradeCopyMarker))
					if err != nil || !bytes.HasPrefix(marker, []byte("noust-upgrade-copy-v1 16 18\n")) {
						t.Fatal("the staged seal did not describe the v16→v18 conversion")
					}
					if scenario == "prepared-failure" {
						return interrupted
					}
				}
				return nil
			})
			after, statErr := os.Stat(source)
			data, readErr := os.ReadFile(source)
			if statErr != nil || !same(before, after) || before.Mode() != after.Mode() ||
				readErr != nil || !bytes.Equal(data, fixture) {
				t.Fatal("v16 fixture bytes or identity were changed")
			}
			want := error(nil)
			expectedPhases := ""
			names := []string{"snapshot.db"}
			switch scenario {
			case "cross-pin":
				want = errCopySource
			case "sidecar":
				want = errPath
				names = append(names, "snapshot.db-wal")
				preserved, e := os.ReadFile(source + "-wal")
				if e != nil || !bytes.Equal(preserved, sidecar) {
					t.Fatal("a refused source sidecar was altered")
				}
			case "prepared-failure":
				want = interrupted
				expectedPhases = "prepared"
			case "success":
				names = append(names, "v18")
				expectedPhases = "prepared,published"
			}
			if err != want || strings.Join(phases, ",") != expectedPhases || !only(lab, names...) {
				t.Fatalf("unexpected error or publication phases: %v, %v", err, phases)
			}
			if want != nil {
				if got != (upgradeCopyReport{}) {
					t.Fatal("refusal returned success metadata")
				}
				return
			}
			output, readErr := os.ReadFile(filepath.Join(root, "state", "noust.db"))
			if readErr != nil || got.Operation != "upgrade-copy" || !got.LocalOnly ||
				got.From != 16 || got.To != 18 || got.SourceSHA256 != upgrade.CopyFixtureV16SHA256 ||
				got.SHA256 != copySHA(output) {
				t.Fatal("successful v16→v18 report did not pin the exact output")
			}
		})
	}
}
