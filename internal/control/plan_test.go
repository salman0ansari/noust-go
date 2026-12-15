// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package control

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	older  ReleaseID = "20240101-102030-nogit"
	first  ReleaseID = "20260215-113000-fffffff"
	second ReleaseID = "20260215-113000-aaaaaaa-2"
	tenth  ReleaseID = "20260215-113000-1000000-10"
)

func inventory() Inventory {
	return Inventory{Current: second, Present: map[ReleaseID]ReleaseStatus{older: NoRow, first: Superseded, second: Active, tenth: RolledBack}}
}

func TestSelection(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		current, target, want ReleaseID
		op                    Operation
		err                   error
	}{
		{"implicit predecessor", tenth, "", second, Rollback, nil},
		{"suffix beats commit", second, "", first, Rollback, nil},
		{"explicit forward", second, tenth, tenth, Activate, nil},
		{"first selection", "", second, second, Activate, nil},
		{"missing current", "", "", "", "", ErrNoCurrent},
		{"oldest", older, "", "", "", ErrOldest},
		{"absent", first, "20260215-113000-aaaaaaa", "", "", ErrUnknown},
		{"unknown current", "20200101-000000-nogit", first, "", "", ErrInventory},
		{"same active", second, second, second, NoChange, nil},
		{"legacy target", first, "", older, Rollback, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := inventory()
			v.Current = tc.current
			got, err := Decide(v, Request{Target: tc.target})
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err != nil {
				if got != (Plan{}) {
					t.Fatal("refusal returned executable plan")
				}
				return
			}
			want := Plan{Target: tc.want, Previous: tc.current, Operation: tc.op, Trigger: CLI, Legacy: tc.want == older}
			if got != want {
				t.Fatalf("plan = %+v, want %+v", got, want)
			}
		})
	}
}

func TestOrderAndValidity(t *testing.T) {
	ids := []ReleaseID{
		"20240229-235959-aaaaaaa", "20240229-235959-aaaaaaa-1", "20240229-235959-fffffff",
		"20240229-235959-aaaaaaa-2", "20240229-235959-nogit-10", "20240229-235959-aaaaaaa-99999999999999999999999999",
		"20240301-000000-nogit",
	}
	for i, id := range ids {
		if !valid(id) {
			t.Fatalf("invalid %q", id)
		}
		for j, other := range ids {
			if before(id, other) != (i < j) {
				t.Fatalf("wrong order: %s vs %s", id, other)
			}
		}
	}
	for _, id := range []ReleaseID{
		"20260229-120000-abcdef0", "00000101-010101-abcdef0", "20260219-240000-abcdef0",
		"20260320-220000-abcDEF0", "20260320-220000-abcdef00", "20260320-220000-nogit-0",
		"20260320-220000-nogit-02", "20260320-220000-nogit\n", "../not-a-release",
		ReleaseID("20260320-220000-nogit-" + strings.Repeat("9", 235)),
	} {
		if _, err := Decide(inventory(), Request{Target: id}); !errors.Is(err, ErrRequest) {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestSelectionChecksStatusBeforeSchema(t *testing.T) {
	v := inventory()
	v.Present[first] = Built
	v.Present[second] = Built // actual selection takes priority
	v.Deployments = []Deployment{{ID: 42, SchemaChanged: true}}
	for _, q := range []Request{{}, {Target: first}, {Target: first, SchemaConfirmed: true}} {
		if _, err := Decide(v, q); !errors.Is(err, ErrUnserved) {
			t.Fatalf("built release: %v", err)
		}
	}
	if p, err := Decide(v, Request{Target: second}); err != nil || p.Operation != NoChange {
		t.Fatal(p, err)
	}
	v.Present[first] = Failed
	// Like Python direct activation: failed on disk is not never-served.
	if p, err := Decide(v, Request{Target: first, SchemaConfirmed: true}); err != nil || p.Operation != Rollback {
		t.Fatal(p, err)
	}
	v.Present[first] = "unexpected"
	if _, err := Decide(v, Request{Target: first}); !errors.Is(err, ErrInventory) {
		t.Fatal(err)
	}
}

func TestSchemaWindow(t *testing.T) {
	v := inventory()
	v.Deployments = []Deployment{
		{ID: 42, StartedAt: "2026-05-02", Release: second, SchemaChanged: true},
		{ID: 35, StartedAt: "2026-05-01", Release: first, SchemaChanged: true},
		{ID: 29, StartedAt: "2026-05-01", Release: first},
		{ID: 39, StartedAt: "2026-04-30", Release: second, SchemaChanged: true},
		{ID: 15, StartedAt: "2026-04-29", Release: tenth},
	}
	for _, tc := range []struct {
		target ReleaseID
		ids    []int64
	}{
		{first, []int64{39, 42}},     // newest build, then greater IDs regardless of time
		{older, []int64{35, 39, 42}}, // older target outside the window
		{tenth, []int64{35, 39, 42}}, // known forward target with intervening changes
	} {
		got, err := Decide(v, Request{Target: tc.target})
		var blocked *SchemaChange
		if got != (Plan{}) || !errors.As(err, &blocked) || !reflect.DeepEqual(blocked.IDs, tc.ids) {
			t.Fatalf("target %s: %+v %#v", tc.target, got, err)
		}
		if _, err := Decide(v, Request{Target: tc.target, SchemaConfirmed: true}); err != nil {
			t.Fatal(err)
		}
	}
	v.Deployments = v.Deployments[:4]
	if _, err := Decide(v, Request{Target: tenth}); err != nil {
		t.Fatal(err)
	}
	v.Deployments = make([]Deployment, SchemaWindow)
	for i := range v.Deployments {
		v.Deployments[i].ID = int64(len(v.Deployments) - i)
	}
	v.Deployments[SchemaWindow-1].SchemaChanged = true
	var blocked *SchemaChange
	if _, err := Decide(v, Request{}); !errors.As(err, &blocked) || !reflect.DeepEqual(blocked.IDs, []int64{1}) {
		t.Fatal(err)
	}
	v.Deployments = append(v.Deployments, Deployment{})
	if _, err := Decide(v, Request{}); !errors.Is(err, ErrInventory) {
		t.Fatal(err)
	}
}

func TestMalformedHistory(t *testing.T) {
	for _, rows := range [][]Deployment{
		{{ID: 0}}, {{ID: 3}, {ID: 3}}, {{ID: 3}, {ID: 4}},
		{{ID: 4, StartedAt: "a"}, {ID: 2, StartedAt: "b"}},
	} {
		v := inventory()
		v.Deployments = rows
		if _, err := Decide(v, Request{}); !errors.Is(err, ErrInventory) {
			t.Errorf("%v: %v", rows, err)
		}
	}
}
