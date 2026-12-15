// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package deployguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
)

func TestPinnedPythonGate(t *testing.T) {
	raw, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string               `json:"name"`
		Domain    string               `json:"domain"`
		Automatic bool                 `json:"automatic"`
		Preview   bool                 `json:"preview"`
		Paused    bool                 `json:"paused"`
		PausedBy  *string              `json:"paused_by"`
		Now       time.Time            `json:"now"`
		Rows      []freezeschedule.Row `json:"rows"`
		Kind      Kind                 `json:"kind"`
		FreezeID  *int64               `json:"freeze_id"`
		Scope     *string              `json:"freeze_domain"`
		Actor     *string              `json:"expected_paused_by"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("expected substantive oracle coverage, got %d cases", len(cases))
	}
	seen := make(map[string]bool, len(cases))
	for _, c := range cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("invalid or duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			in := Input{
				Domain: c.Domain, Automatic: c.Automatic, Preview: c.Preview,
				Paused: c.Paused, PausedBy: c.PausedBy, Now: c.Now, Rows: c.Rows,
			}
			want := Decision{Kind: c.Kind, FreezeID: c.FreezeID, FreezeDomain: c.Scope, PausedBy: c.Actor}
			check := func() {
				t.Helper()
				got, err := Evaluate(in)
				if err != nil || !reflect.DeepEqual(got, want) {
					gotJSON, _ := json.Marshal(got)
					wantJSON, _ := json.Marshal(want)
					t.Fatalf("got %s, err %v; want %s", gotJSON, err, wantJSON)
				}
			}
			check()
			in.Rows = slices.Clone(in.Rows)
			slices.Reverse(in.Rows)
			check()
		})
	}
}

func TestDetachedSafety(t *testing.T) {
	now := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	t.Run("preview-does-not-consult-absent-freezes-or-pause", func(t *testing.T) {
		got, err := Evaluate(Input{Domain: "sample.test", Preview: true, Automatic: true, Paused: true, Now: now})
		if err != nil || got != (Decision{Kind: Open}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("missing-snapshot-has-no-outcome", func(t *testing.T) {
		got, err := Evaluate(Input{Domain: "sample.test", Paused: true, Automatic: true, Now: now})
		if !errors.Is(err, freezeschedule.ErrSnapshot) || got != (Decision{}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("invalid-snapshot-has-no-outcome", func(t *testing.T) {
		in := Input{Domain: "sample.test", Now: now, Rows: []freezeschedule.Row{{ID: 0, StartsAt: now}}}
		got, err := Evaluate(in)
		if !errors.Is(err, freezeschedule.ErrSnapshot) || got != (Decision{}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("scope-output-does-not-alias-input", func(t *testing.T) {
		domain := "sample.test"
		in := Input{Domain: domain, Now: now, Rows: []freezeschedule.Row{{ID: 1, Domain: &domain, StartsAt: now}}}
		got, err := Evaluate(in)
		if err != nil || got.Kind != Frozen || got.FreezeDomain == nil {
			t.Fatalf("got %+v, %v", got, err)
		}
		*got.FreezeDomain = "changed.test"
		if domain != in.Domain {
			t.Fatal("result aliased the input scope")
		}
	})
	t.Run("actor-output-does-not-alias-input", func(t *testing.T) {
		actor := "operator"
		in := Input{Domain: "sample.test", Now: now, Automatic: true, Paused: true, PausedBy: &actor, Rows: []freezeschedule.Row{}}
		got, err := Evaluate(in)
		if err != nil || got.Kind != Paused || got.PausedBy == nil {
			t.Fatalf("got %+v, %v", got, err)
		}
		*got.PausedBy = "changed"
		if actor != "operator" {
			t.Fatal("result aliased the input actor")
		}
	})
}
