// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/dbbackupfixture"
)

func cliBackup[T any](t *testing.T, want int, args ...string) T {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), args, &stdout, &stderr); code != want {
		t.Fatalf("status %d, expected %d: %s", code, want, stderr.String())
	}
	var result T
	if want == 0 {
		if stderr.Len() != 0 || strings.Contains(stdout.String(), "/tmp/") || strings.Contains(stdout.String(), "fixture-Café") ||
			json.Unmarshal(stdout.Bytes(), &result) != nil {
			t.Fatal("malformed result or private fixture data leaked")
		}
	} else if stdout.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "/tmp/") {
		t.Fatal("refusal leaked an unverified result or path")
	}
	return result
}

func TestDatabaseBackupFixtureCLI(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("ordinary fixture user required")
	}
	parent, err := os.MkdirTemp("/tmp", "noust-db-cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(parent)
	source := filepath.Join(parent, "noust-pg-backup-clitest")
	target := filepath.Join(parent, "noust-pg-rehearsal-clitest")
	p := cliBackup[dbbackupfixture.Plan](t, 0, "seed", "--output", source, "--encoding", "gzip")
	read := cliBackup[dbbackupfixture.Plan](t, 0, "verify", "--root", source)
	if p != read {
		t.Fatal("verify did not confirm the seeded filesystem")
	}
	cliBackup[dbbackupfixture.Receipt](t, 2, "rehearse", "--root", source, "--output", target)
	cliBackup[dbbackupfixture.Plan](t, 2, "verify", "--root", source, "--root", source)
	cliBackup[dbbackupfixture.Plan](t, 2, "seed", "--output", target, "--encoding", "other")
	cliBackup[dbbackupfixture.Receipt](t, 1, "rehearse", "--root", source, "--expect", strings.Repeat("a", 64), "--output", target)
	actual := cliBackup[dbbackupfixture.Receipt](t, 0, "rehearse", "--root", source, "--expect", p.ReviewSHA256, "--output", target)
	restored := cliBackup[dbbackupfixture.Receipt](t, 0, "readback", "--root", target, "--expect", actual.ReceiptSHA256)
	if actual != restored || actual.Plan != p || actual.SnapshotBytes <= 100 {
		t.Fatal("rehearsal receipt lost reviewed backup evidence")
	}
	cliBackup[dbbackupfixture.Receipt](t, 1, "readback", "--root", target, "--expect", p.ReviewSHA256)
}
