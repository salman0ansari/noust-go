// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package projectshape

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The reference records actual TeamStore results on the synthetic owners.
// Syntax must be independent of database contents: a conflict, absent owner
// or rolled-back insert is not a request to silently change the selector.
func TestTeamStoreReference(t *testing.T) {
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref struct {
		Source     string
		Production struct{ Slug, Name string }
		Cases      []struct {
			Args    []string
			Outcome string
			Shape   Creation
		}
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		t.Fatal(err)
	}
	if ref.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(ref.Cases) != 16 ||
		ref.Production.Slug != ProductionSlug || ref.Production.Name != ProductionName {
		t.Fatal("unexpected upstream reference")
	}
	for i, tc := range ref.Cases {
		got, err := Parse(tc.Args)
		switch tc.Outcome {
		case "created":
			if err != nil || got != tc.Shape {
				t.Fatalf("case %d: shape mismatch: %+v, %v", i, got, err)
			}
		case "duplicate", "missing", "rollback":
			if err != nil {
				t.Fatalf("case %d: valid syntax refused", i)
			}
		case "invalid":
			if err != ErrInvalid || got != (Creation{}) {
				t.Fatalf("case %d: malformed syntax accepted", i)
			}
		default:
			t.Fatalf("case %d: unknown reference outcome", i)
		}
	}
}

func TestParseExplicitSelectors(t *testing.T) {
	maxSlug := strings.Repeat("x", 40)
	maxName := strings.Repeat("界", 80)
	for _, tc := range []struct {
		args []string
		want Creation
	}{
		{[]string{"project", "create", " " + maxName + " ", "--team", " a ", "--slug", maxSlug},
			Creation{Kind: "project", Team: "a", Slug: maxSlug, Name: maxName}},
		{[]string{"environment", "create", " QA 🧪 ", "--slug", " V--2 ", "--project", "9", "--team", "D"},
			Creation{Kind: "environment", Team: "d", Project: "9", Slug: "v--2", Name: "QA 🧪"}},
		{[]string{"environment", "create", "Team's stage", "--team", " A ", "--slug", "X", "--project", "B"},
			Creation{Kind: "environment", Team: "a", Project: "b", Slug: "x", Name: "Team's stage"}},
	} {
		before := slices.Clone(tc.args)
		got, err := Parse(tc.args)
		if got != tc.want || err != nil || !slices.Equal(tc.args, before) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
}

func TestParseNeverDefaultsOrGuesses(t *testing.T) {
	refuse := func(args []string) {
		t.Helper()
		got, err := Parse(args)
		if err != ErrInvalid || got != (Creation{}) {
			t.Fatalf("malformed request did not produce the fixed error and a zero result: %q", args)
		}
	}
	base := []string{"environment", "create", "Staging", "--team", "default", "--project", "shop", "--slug", "eu"}
	for end := 0; end < len(base); end++ {
		refuse(base[:end])
	}
	for _, args := range [][]string{
		{"project", "create", "Display", "--team", "default"},
		{"project", "create", "Display", "--slug", "p"},
		{"project", "create", "Display", "--project", "shop", "--slug", "p"},
		{"project", "create", "Display", "--team", "default", "--team", "east"},
		{"environment", "create", "Display", "--team", "default", "--slug", "p"},
		{"environment", "create", "Display", "--project", "shop", "--slug", "p"},
		{"environment", "create", "Display", "--project", "shop", "--team", "east"},
		append(slices.Clone(base), "--slug", "duplicate"),
	} {
		refuse(args)
	}
	for index, bad := range map[int][]string{
		0: {"team", "project", "Environment", "env", "environment "},
		1: {"rename", "CREATE", "set", "delete"},
		2: {"", "  ", " -option", "\x00", "a\tb", "\nname", "\x7f", "a\u200bb", "a\u202eb", "\xff", strings.Repeat("界", 81)},
		3: {"--project", "--slug", "--Team", "--team=east", "team"},
		5: {"--team", "--slug", "--project=shop"},
		7: {"--project", "--team", "--unknown"},
	} {
		for _, v := range bad {
			args := slices.Clone(base)
			args[index] = v
			refuse(args)
		}
	}
	for _, index := range []int{4, 6, 8} {
		for _, v := range []string{"", "  ", "-p", "p-", "a_b", "a/b", "x.y", "x y", "--slug", "\tteam", "p\n", "a\x00b", "\xff", "K", "İ", "é", "\u00a0team", strings.Repeat("z", 41)} {
			args := slices.Clone(base)
			args[index] = v
			refuse(args)
		}
	}
}
