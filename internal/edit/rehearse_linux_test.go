// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/upgrade"
)

func TestPinnedRehearsal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("ordinary user required")
	}
	t.Setenv("NOUST_DATA_DIR", "/do/not/use")
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	src := filepath.Join(dir, "snapshot.db")
	must(t, os.WriteFile(src, nil, 0600))
	db, err := sql.Open("sqlite3", src)
	must(t, err)
	_, err = db.Exec(string(bytesOf(t, "../upgrade/testdata/v16.sql")))
	must(t, err)
	must(t, db.Close())
	pin := sum(t, src)
	ctx := context.Background()
	invoke := func(code int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		got := Run(ctx, append([]string{"rehearse"}, args...), &out, &stderr)
		data := out.String() + stderr.String()
		if got != code || (got == 0) != (out.Len() > 0) || (got != 0) != (stderr.Len() > 0) || strings.Contains(data, dir) || strings.Contains(data, "PRIVATE") || sum(t, src) != pin {
			t.Fatalf("status=%d expected=%d or source/output mismatch: %s", got, code, stderr.String())
		}
		return out.String()
	}
	args := []string{"--from", src, "--sha256", pin}
	first := invoke(0, args...)
	var report upgrade.Report
	must(t, json.Unmarshal([]byte(first), &report))
	if !report.Rehearsal || report.From != 16 || report.To != 18 || len(report.Steps) != 2 || !report.Steps[0].Advance || !report.Steps[1].Advance {
		t.Fatal(report)
	}
	must(t, os.Chmod(src, 0400))
	if first != invoke(0, "--sha256", pin, "--from", src) || !only(dir, "snapshot.db") {
		t.Fatal("unstable report or extra files")
	}
	invoke(2, "--from", src, "--from", src)
	invoke(2, "--root", dir, "--sha256", pin)
	invoke(2, "--from", src, "--sha256", strings.Repeat("A", 64))
	invoke(2, "--from", filepath.Join(dir, "noust.db"), "--sha256", pin)
	invoke(2, append(args, "--apply")...)
	invoke(1, "--from", src, "--sha256", strings.Repeat("0", 64))
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		must(t, os.WriteFile(src+suffix, []byte("PRIVATE"), 0600))
		invoke(1, args...)
		must(t, os.Remove(src+suffix))
	}
	must(t, os.Chmod(src, 0644))
	invoke(1, args...)
	must(t, os.Chmod(src, 0400))
	must(t, os.Chmod(dir, 0755))
	invoke(1, args...)
	must(t, os.Chmod(dir, 0700))
	link := filepath.Join(dir, "linked")
	must(t, os.Link(src, link))
	invoke(1, args...)
	must(t, os.Remove(link))
	alias := filepath.Join(dir, "alias")
	must(t, os.Symlink(dir, alias))
	invoke(1, "--from", filepath.Join(alias, "snapshot.db"), "--sha256", pin)
	must(t, os.Remove(alias))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	ctx = canceled
	invoke(1, args...)
	if !only(dir, "snapshot.db") {
		t.Fatal("rehearsal left application files behind")
	}
}

func TestMalformedRehearsalHasNoPartialOutput(t *testing.T) {
	s := fixture(t, "")
	var out, stderr bytes.Buffer
	got := Run(context.Background(), []string{"rehearse", "--from", s.source, "--sha256", s.pin}, &out, &stderr)
	if got != 1 || out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "PRIVATE") || sum(t, s.source) != s.pin {
		t.Fatal("noncanonical v18 copy should fail without leaking a partial result")
	}
}
