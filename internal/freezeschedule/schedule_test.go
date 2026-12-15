// SPDX-License-Identifier: AGPL-3.0-or-later

package freezeschedule

import (
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

//go:embed testdata/cases.json
var pinnedCases []byte

func TestPinnedPythonFreezeDecisions(t *testing.T) {
	var cases []struct {
		Name   string    `json:"name"`
		Now    time.Time `json:"now"`
		Domain string    `json:"domain"`
		Rows   []Row     `json:"rows"`
		Decision
	}
	if err := json.Unmarshal(pinnedCases, &cases); err != nil || len(cases) != 27 {
		t.Fatalf("expected pinned source cases, got %d: %v", len(cases), err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := Evaluate(c.Rows, c.Domain, c.Now)
			if err != nil || !reflect.DeepEqual(got, c.Decision) {
				t.Fatalf("got %+v (%v); expected %+v", got, err, c.Decision)
			}
			// Storage ordering is not required of the detached caller.
			reversed := slices.Clone(c.Rows)
			slices.Reverse(reversed)
			want := c.Decision
			want.States = slices.Clone(want.States)
			slices.Reverse(want.States)
			got, err = Evaluate(reversed, c.Domain, c.Now)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("reversed rows gave %+v (%v); expected %+v", got, err, want)
			}
		})
	}
}

func TestInvalidDetachedFreezeInputNoDecision(t *testing.T) {
	base := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	before := base.Add(-time.Minute)
	badScope := "invalid scope"
	nano := base.Add(time.Nanosecond)
	for _, tc := range []struct {
		name   string
		rows   []Row
		domain string
		now    time.Time
		want   error
	}{
		{"missing-snapshot", nil, "web.test", base, ErrSnapshot},
		{"too-many", make([]Row, MaxRows+1), "web.test", base, ErrSnapshot},
		{"blank-domain", []Row{}, "", base, ErrInput},
		{"submicro-clock", []Row{}, "web.test", nano, ErrInput},
		{"far-clock", []Row{}, "web.test", time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), ErrInput},
		{"duplicate", []Row{{ID: 1, StartsAt: base}, {ID: 1, StartsAt: base}}, "web.test", base, ErrSnapshot},
		{"invalid-id", []Row{{StartsAt: base}}, "web.test", base, ErrSnapshot},
		{"inverted", []Row{{ID: 1, StartsAt: base, EndsAt: &before}}, "web.test", base, ErrSnapshot},
		{"invalid-scope", []Row{{ID: 1, StartsAt: base, Domain: &badScope}}, "web.test", base, ErrSnapshot},
		{"invalid-lift", []Row{{ID: 1, StartsAt: base, LiftedAt: &nano}}, "web.test", base, ErrSnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Evaluate(tc.rows, tc.domain, tc.now)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, Decision{}) {
				t.Fatalf("expected no decision and %v; got %+v (%v)", tc.want, got, err)
			}
		})
	}
}
