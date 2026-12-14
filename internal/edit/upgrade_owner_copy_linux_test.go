//go:build linux && (amd64 || arm64)

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyntheticOwnerProfileRequiresExplicitStrictPrivateInput(t *testing.T) {
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		t.Skip("upgrade-copy requires an ordinary account")
	}
	const pin = "8ac1b841e89d2500558ac7c0b15769f0ab39aadc10b3850b57c31ae1d60690e3"
	lab := t.TempDir()
	if err := os.Chmod(lab, 0700); err != nil {
		t.Fatal(err)
	}
	source, root := filepath.Join(lab, "snapshot.db"), filepath.Join(lab, "upgraded")
	input := upgradeFixtureFile(t, "../upgrade/testdata/upgrade_profile_v17_compact.db.gz", pin)
	if err := os.WriteFile(source, input, 0400); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"upgrade-copy", "--root", root, "--from", source, "--sha256", pin}
	opted := append(append([]string(nil), base...), "--profile", "synthetic-v17-owners")
	call := func(args []string, want int) string {
		t.Helper()
		var out, stderr bytes.Buffer
		got := Run(context.Background(), args, &out, &stderr)
		if got != want || want != 0 && out.Len() != 0 || strings.Contains(stderr.String(), lab) {
			t.Fatalf("wanted %d, got %d, stdout bytes %d", want, got, out.Len())
		}
		return out.String()
	}
	call(base, 1)
	call(append(append([]string(nil), base...), "--profile", "wrong-profile"), 2)
	call(append(append([]string(nil), opted...), "--profile", "synthetic-v17-owners"), 2)
	if !only(lab, "snapshot.db") {
		t.Fatal("refusal left an output without the explicit permitted profile")
	}
	if err := os.Chmod(source, 0600); err != nil {
		t.Fatal(err)
	}
	call(opted, 1)
	if !only(lab, "snapshot.db") {
		t.Fatal("writable source left an output")
	}
	if err := os.Chmod(source, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source+"-wal", []byte("synthetic-sidecar"), 0400); err != nil {
		t.Fatal(err)
	}
	call(opted, 1)
	if !only(lab, "snapshot.db", "snapshot.db-wal") {
		t.Fatal("sidecar refusal mutated the parent")
	}
	if err := os.Remove(source + "-wal"); err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(call(opted, 0)), &report); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, "state", "noust.db"))
	if err != nil || len(report) != 6 || report["operation"] != "upgrade-copy" ||
		report["local_only"] != true || report["source_sha256"] != pin ||
		report["from"] != float64(17) || report["to"] != float64(18) ||
		report["sha256"] != copySHA(body) {
		t.Fatal("owner-only copy did not publish the original six-field pinned result")
	}
	call(opted, 1)
	after, err := os.Stat(source)
	remaining, readErr := os.ReadFile(source)
	if err != nil || readErr != nil || after.Mode() != 0400 || !same(before, after) || !bytes.Equal(input, remaining) {
		t.Fatal("original owner fixture changed")
	}
	if !only(root, upgradeCopyMarker, "state") || !only(filepath.Join(root, "state"), "noust.db") {
		t.Fatal("unexpected published files or sidecars")
	}
}
