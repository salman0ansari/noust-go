// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/recipes"
)

const privateMarker = "PRIVATE-NOUST-RECIPE-9RSQ"

func TestRecipeList(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"HOME", "NOUST_DATA_DIR", "XDG_CONFIG_HOME"} {
		t.Setenv(key, root)
	}
	marker := filepath.Join(root, privateMarker+".yaml")
	if err := os.WriteFile(marker, []byte(privateMarker), 0400); err != nil {
		t.Fatal(err)
	}
	call := func(code int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		got := run(context.Background(), args, &out, &stderr)
		if got != code || (code == 0) != (out.Len() > 0) || (code != 0) != (stderr.Len() > 0) {
			t.Fatalf("exit %d want %d; stdout %d, stderr %d", got, code, out.Len(), stderr.Len())
		}
		for _, s := range []string{root, privateMarker, "\x1b"} {
			if strings.Contains(out.String()+stderr.String(), s) {
				t.Fatal("leaked path, input or control character")
			}
		}
		return out.String()
	}

	for _, args := range [][]string{{"--help"}, {"recipe", "-h"}, {"recipe", "list", "--help"}} {
		if !strings.Contains(call(0, args...), "recipe list --origin shipped") {
			t.Fatal("missing usage")
		}
	}
	all := call(0, "recipe", "list", "--origin", "shipped", "--json")
	if all != call(0, "--json", "recipe", "list", "--origin=shipped", "--query=", "--tag=") {
		t.Fatal("global JSON or empty search changed the catalogue")
	}
	var items, actual any
	catalog, err := os.ReadFile("../../internal/recipes/data/catalog.json")
	if err != nil || json.Unmarshal(catalog, &items) != nil || json.Unmarshal([]byte(all), &actual) != nil {
		t.Fatal("invalid catalogue output")
	}
	want := map[string]any{
		"scope": "shipped_metadata", "source_commit": recipes.SourceCommit,
		"availability": "catalogue_only", "tested": "recorded_harness_run",
		"items": items, "total": float64(440), "problems": []any{},
	}
	if !reflect.DeepEqual(actual, want) {
		t.Fatal("changed, missing, extra or reordered catalogue fields")
	}

	filtered := call(0, "recipe", "list", "--origin=shipped", "-q", "PASSWORD\tmanager", "--category", "security", "--kind=compose", "--tag", "VAULT", "--tested")
	for _, part := range []string{"Shipped recipes: 1.", "not checks on this machine", "vaultwarden  Vaultwarden 1.37.4", "[tested 1.37.4 on 2026-10-29]"} {
		if !strings.Contains(filtered, part) {
			t.Errorf("missing %s", part)
		}
	}
	unavailable := call(0, "recipe", "list", "--reason=archived", "--untested", "--origin", "shipped")
	if !strings.Contains(unavailable, "Shipped recipes: 2.") || !strings.Contains(unavailable, "[unavailable: archived]") ||
		!strings.Contains(unavailable, "[no run recorded]") || !strings.Contains(unavailable, "Whoogle Search 1.2.4") {
		t.Fatal("incorrect unavailable card")
	}
	warnings := call(0, "recipe", "list", "--origin=shipped")
	if strings.Count(warnings, "[root-equivalent: ") != 9 {
		t.Fatal("missing risk labels")
	}
	empty := call(0, "recipe", "list", "--origin=shipped", "--tested", "--unavailable", "--json")
	if !strings.Contains(empty, `"items":[],"total":0`) {
		t.Fatal("empty result was not an array")
	}
	if !strings.Contains(call(0, "recipe", "list", "--origin", "shipped", "--query", privateMarker), "No recipe matches.") {
		t.Fatal("read local metadata")
	}

	for _, args := range [][]string{
		nil, {"list"}, {"list", "--origin", "operator"}, {"list", "--origin=catalog"},
		{"show", privateMarker}, {"install", privateMarker}, {"add", marker}, {"update", privateMarker}, {"outdated"},
		{"list", "--origin", "shipped", "--help", privateMarker}, {"--help", privateMarker},
		{"list", "--origin=shipped", "--origin", "shipped"},
	} {
		call(2, append([]string{"recipe"}, args...)...)
	}
	for _, args := range [][]string{
		{"--category", "Security"}, {"--category="}, {"--reason", "license"}, {"--reason="},
		{"--tag"}, {"--kind", "docker"}, {"--kind="}, {"--query", "--tested"},
		{"--tested", "--untested"}, {"--tested=false"}, {"--unavailable=yes"}, {"--json", "--json"},
		{"--query", privateMarker, "-q", "duplicate"}, {"--query", strings.Repeat("a ", 33)},
		{"--query", "\x1b" + privateMarker}, {"--tag", "\xff"}, {"--query", strings.Repeat("x", 513)},
		{"--tag", strings.Repeat("x", 129)}, {"--tag", "a", "--tag", "a"}, {"--"}, {"--refresh"},
		{"--version"}, {"--repo", marker}, {"--deploy"}, {"--var", privateMarker}, {privateMarker},
	} {
		call(2, append([]string{"recipe", "list", "--origin", "shipped"}, args...)...)
	}
	call(2, "--json", "recipe", "list", "--origin=shipped", "--json")
	data, err := os.ReadFile(marker)
	entries, e := os.ReadDir(root)
	if err != nil || e != nil || len(entries) != 1 || string(data) != privateMarker {
		t.Fatal("modified local state")
	}
}

type recipeShortWriter bool

func (w recipeShortWriter) Write(b []byte) (int, error) {
	if w {
		return len(b) - 1, nil
	}
	return 0, errors.New(privateMarker)
}

func TestRecipeOutputFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	args := []string{"recipe", "list", "--origin=shipped", "--json"}
	for _, writer := range []recipeShortWriter{true, false} {
		var errOut bytes.Buffer
		if run(ctx, args, writer, &errOut) != 1 || errOut.Len() == 0 || strings.Contains(errOut.String(), privateMarker) {
			t.Fatal("did not report output failure safely")
		}
	}
	cancel()
	var out, errOut bytes.Buffer
	if run(ctx, args, &out, &errOut) != 1 || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatal("cancelled command returned output or reported success")
	}
}
