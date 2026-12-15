// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func createReuseFiles(t *testing.T, root string, entries map[string]json.RawMessage) {
	t.Helper()
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range entries {
		at := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(at), 0700); err != nil {
			t.Fatal(err)
		}
		var contents string
		if json.Unmarshal(value, &contents) == nil {
			if err := os.WriteFile(at, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var spec struct {
			Directory bool
			Link      string
		}
		if json.Unmarshal(value, &spec) != nil {
			t.Fatal("invalid detached fixture value")
		}
		if spec.Directory {
			if err := os.MkdirAll(at, 0700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Symlink(spec.Link, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPinnedPythonDependencyChoices(t *testing.T) {
	var rows []struct {
		Name      string
		Old, New  map[string]json.RawMessage
		Facts     map[string]string
		Base      string
		NoCache   bool `json:"no_cache"`
		Cache     *bool
		Install   []string
		GoRefusal string `json:"go_refusal"`
		Python    struct {
			Reused        bool
			Directories   []string
			PartialCopies []string `json:"partial_copies_before_fallback"`
		}
	}
	raw, err := os.ReadFile("testdata/reuse_cases.json")
	if err != nil || json.Unmarshal(raw, &rows) != nil || len(rows) != 86 {
		t.Fatal("fixed Python dependency reference unavailable")
	}
	for _, tc := range rows {
		t.Run(tc.Name, func(t *testing.T) {
			root := t.TempDir()
			createReuseFiles(t, filepath.Join(root, "candidate"), tc.New)
			if tc.Old != nil {
				createReuseFiles(t, filepath.Join(root, "active"), tc.Old)
			}
			facts, _ := json.Marshal(tc.Facts)
			if err := os.WriteFile(filepath.Join(root, "runtime.json"), facts, 0600); err != nil {
				t.Fatal(err)
			}
			dir, err := os.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			build, err := descend(dir, filepath.ToSlash(filepath.Join("candidate", tc.Base)))
			if err != nil {
				t.Fatal(err)
			}
			defer build.Close()
			e, reason := planDependencies(context.Background(), dir, build,
				Config{Base: tc.Base, Cache: tc.Cache, Install: tc.Install}, tc.NoCache)
			var got []string
			for _, s := range e.Stamps {
				got = append(got, s.Directory)
			}
			if tc.GoRefusal != "" {
				if !tc.Python.Reused || reason != tc.GoRefusal || len(got) != 0 {
					t.Fatalf("deliberate stricter input boundary: reason=%q dirs=%v", reason, got)
				}
				return
			}
			if (reason == "") != tc.Python.Reused || !slices.Equal(got, tc.Python.Directories) {
				t.Fatalf("Python reused=%v %v; Go reason=%q dirs=%v", tc.Python.Reused, tc.Python.Directories, reason, got)
			}
			if tc.Python.Reused && !ValidDigest(e.sha()) {
				t.Fatal("eligible decision omitted its exact evidence fingerprint")
			}
			if len(tc.Python.PartialCopies) != 0 {
				// An unchanged Go filesystem cannot inherit the Python
				// prior-copy side effect on a late refusal.
				if len(got) != 0 {
					t.Fatal("later refusal carried partial dependency permission")
				}
				for _, name := range tc.Python.PartialCopies {
					got := filepath.Join(root, "candidate", tc.Base, name)
					if _, err := os.Lstat(got); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("pure Go decision wrote a dependency directory:", err)
					}
				}
			}
		})
	}
}

func TestReuseDefensiveFactsAndInputs(t *testing.T) {
	for name, raw := range map[string]string{
		"nil": "null", "array": "[]", "empty": "", "unfinished": `{"node":`,
		"number": `{"node":1}`, "null": `{"node":null}`, "trailing": "{}x",
		"object": `{"node":{"v":"x"}}`, "duplicate": `{"node":"a","node":"b"}`,
		"invalid_utf8": "{\"node\":\"\xff\"}", "oversize_value": "{\"node\":\"" + strings.Repeat("x", 4097) + "\"}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := flatStrings([]byte(raw)); ok {
				t.Fatalf("invalid %s was treated as runtime observation", name)
			}
		})
	}
	if v, ok := flatStrings([]byte(`{ "node": "v1", "pnpm": "2" }`)); !ok || v["pnpm"] != "2" {
		t.Fatal("valid flat version fact was not recognized")
	}
}
