// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build cgo

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type shortSchemaWriter struct{}

func (shortSchemaWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

// The independent witnesses are the complete ordered Python catalogue
// and seed metadata, not the outputs of the two partial Go schema labs.
func TestFreshSchemaCommand(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(state, "noust.db")
	if err := os.WriteFile(closed, []byte("PRIVATE synthetic non-database"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOUST_DATA_DIR", base)
	t.Setenv("SQLITE_TMPDIR", state)
	call := func(ctx context.Context, want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := run(ctx, append([]string{"snapshot", "schema-check"}, args...), &out, &stderr)
		if code != want || (want == 0) != (out.Len() > 0) || (want != 0) != (stderr.Len() > 0) ||
			strings.Contains(out.String()+stderr.String(), base) || strings.Contains(out.String()+stderr.String(), "PRIVATE") {
			t.Fatalf("unexpected output or exit %d (wanted %d)", code, want)
		}
		return out.String()
	}
	for _, h := range []string{"help", "--help", "-h"} {
		if !strings.Contains(call(ctx, 0, h), "Takes no input") {
			t.Fatal("missing command boundary")
		}
	}
	for _, args := range [][]string{{"-"}, {"--from", closed}, {"--root", base}, {"--install"}, {"--output", closed}, {"--help", "PRIVATE"}, {"--sha256", strings.Repeat("a", 64)}} {
		call(ctx, 2, args...)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	call(cancelled, 1)
	actual := call(ctx, 0)
	if actual != call(ctx, 0) {
		t.Fatal("nondeterministic report")
	}
	var got map[string]any
	expected := map[string]any{
		"operation": "schema-check", "structural_only": true, "reference_commit": "7dc982b8e1c8e5a472e2a0d538187e491637cc4e",
		"product_version": "4.3.0", "schema_version": 18.0, "application_tables": 183.0,
		"sqlite_tables": 1.0, "application_columns": 1797.0, "indexes": 213.0, "auto_indexes": 141.0,
		"triggers": 8.0, "foreign_keys": 87.0, "role_definitions": 6.0, "accounts": 0.0, "grants": 0.0,
		"fingerprint":    "08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3",
		"in_memory_only": true, "installed": false,
	}
	if json.Unmarshal([]byte(actual), &got) != nil || !reflect.DeepEqual(got, expected) {
		t.Fatal("unexpected keys or deviation from pinned reference")
	}
	var stderr bytes.Buffer
	if run(ctx, []string{"snapshot", "schema-check"}, shortSchemaWriter{}, &stderr) != 1 || stderr.Len() == 0 {
		t.Fatal("partial report was treated as success")
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 1 || entries[0].Name() != "noust.db" {
		t.Fatal("unexpected database or sidecar")
	}
	if data, err := os.ReadFile(closed); err != nil || string(data) != "PRIVATE synthetic non-database" {
		t.Fatal("input was not isolated")
	}
}
