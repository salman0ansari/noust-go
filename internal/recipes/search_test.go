// SPDX-License-Identifier: AGPL-3.0-or-later

package recipes

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestShippedProjection(t *testing.T) {
	var manifest struct {
		Source  string `json:"source_commit"`
		Catalog struct {
			SHA   string `json:"sha256"`
			Bytes int
			Rows  int
		}
		Search struct {
			SHA     string `json:"sha256"`
			Bytes   int
			Vectors int
		}
	}
	raw, err := os.ReadFile("data/manifest.json")
	if err != nil || json.Unmarshal(raw, &manifest) != nil ||
		manifest.Source != SourceCommit || manifest.Catalog.SHA != catalogSHA256 ||
		manifest.Catalog.Bytes != len(catalog) || manifest.Catalog.Rows != 440 {
		t.Fatal("shipped projection and its provenance differ")
	}
	for _, changed := range []string{"", catalog + " ", strings.Repeat("x", 512<<10+1)} {
		if _, err := load(changed); !errors.Is(err, errCatalog) {
			t.Fatal("accepted changed catalogue")
		}
	}

	var vectors []struct {
		Filter Filter
		Names  []string
	}
	raw, err = os.ReadFile("testdata/search.json")
	if err != nil || len(raw) != manifest.Search.Bytes ||
		fmt.Sprintf("%x", sha256.Sum256(raw)) != manifest.Search.SHA ||
		json.Unmarshal(raw, &vectors) != nil || len(vectors) != manifest.Search.Vectors || len(vectors) < 1284 {
		t.Fatal("missing or changed Python search cases")
	}
	for i, v := range vectors {
		rows, err := Search(context.Background(), v.Filter)
		if err != nil || rows == nil {
			t.Fatalf("case %d: unexpected failure (%v)", i, err)
		}
		names := make([]string, len(rows))
		for j, r := range rows {
			names[j] = r.Name
		}
		if !slices.Equal(names, v.Names) {
			t.Fatalf("case %d: order or membership differs; got %d, want %d", i, len(names), len(v.Names))
		}
	}
	t.Logf("matched %d ordered reference cases", len(vectors))
}

func TestFilterLimits(t *testing.T) {
	ctx := context.Background()
	for _, f := range []Filter{
		{Category: "Security"}, {Kind: "Compose"}, {Reason: "license"},
		{Query: "x\x00y"}, {Tag: "\x1b"}, {Query: "\xff"}, {Tag: "\xff"},
		{Tag: strings.Repeat("x", 129)}, {Query: strings.Repeat("🥤", 129)}, {Query: strings.Repeat("x ", 33)},
	} {
		if rows, err := Search(ctx, f); !errors.Is(err, ErrFilter) || rows != nil {
			t.Fatal("accepted invalid filter")
		}
	}
	for _, f := range []Filter{
		{Query: strings.Repeat("🥤", 128)}, {Tag: strings.Repeat("x", 128)}, {Query: strings.Repeat("x ", 32)},
	} {
		if _, err := Search(ctx, f); err != nil {
			t.Fatal("rejected filter at limit")
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if rows, err := Search(stopped, Filter{}); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatal("did not stop on cancellation")
	}
}

func TestPastRunIsNotAVersionOrAvailabilityCheck(t *testing.T) {
	version, reason, yes := "2", "archived", true
	index := []entry{
		{recipe: Recipe{Name: "earlier", Version: &version, UnavailableCode: &reason, Tested: &Run{Version: "1", Current: false}}},
		{recipe: Recipe{Name: "unrecorded", Available: true}},
	}
	got, err := matches(context.Background(), index, Filter{Reason: reason, Tested: &yes}, nil)
	if err != nil || len(got) != 1 || got[0].Name != "earlier" {
		t.Fatal("a past run must match --tested even when the revision differs")
	}
}

func TestSearchResultsAreIndependent(t *testing.T) {
	ctx := context.Background()
	rows, err := Search(ctx, Filter{})
	if err != nil || len(rows) != 440 {
		t.Fatal("incomplete catalogue")
	}
	want, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate every nested field while other goroutines read the same index.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copyRows, err := Search(ctx, Filter{})
			if err != nil {
				t.Error(err)
				return
			}
			for _, r := range copyRows {
				for i := range r.Tags {
					r.Tags[i] = "changed"
				}
				for _, p := range []*string{r.Version, r.UnavailableCode, r.RootEquivalent} {
					if p != nil {
						*p = "changed"
					}
				}
				if r.Tested != nil {
					*r.Tested = Run{}
				}
			}
		}()
	}
	wg.Wait()
	again, err := Search(ctx, Filter{})
	actual, e := json.Marshal(again)
	if err != nil || e != nil || !slices.Equal(want, actual) {
		t.Fatal("a caller changed the shared catalogue")
	}
}
