// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package accessgo

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The expectations here are outputs of the pinned Python functions on
// synthetic rows, not assertions derived from Go's own role definitions.
func TestPythonDecisions(t *testing.T) {
	var oracle struct {
		Source string
		Sets   [][]Permission
		Cases  []struct {
			Name        string
			Roles       []string
			Memberships map[int64]string
			Bindings    []Binding
			Instance    int
			Grants      []int
			Projects    []bool
		}
	}
	raw, err := os.ReadFile("testdata/decisions.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &oracle); err != nil {
		t.Fatal(err)
	}
	if oracle.Source != "7dc982b8e1c8e5a472e2a0d538187e491637cc4e" || len(oracle.Cases) != 32 || len(oracle.Sets) != 23 {
		t.Fatal("unexpected reference revision or matrix")
	}
	places := []Scope{
		{Team, 1}, {Team, 2}, {Team, 3},
		{Project, 1}, {Project, 2}, {Project, 3}, {Project, 4},
		{Environment, 1}, {Environment, 2}, {Environment, 3}, {Environment, 4}, {Environment, 5},
	}
	for _, fixture := range oracle.Cases {
		t.Run(fixture.Name, func(t *testing.T) {
			a, roles, h := fixtures()
			a.Roles, a.Memberships, a.Bindings = fixture.Roles, fixture.Memberships, fixture.Bindings
			p := mustPolicy(t, a, roles, h)
			if len(fixture.Grants) != len(places) || len(fixture.Projects) != len(h.ProjectTeam) {
				t.Fatal("truncated scope matrix")
			}
			for _, permission := range Permissions() {
				if p.CanInstance(permission) != slices.Contains(oracle.Sets[fixture.Instance], permission) {
					t.Errorf("instance %s", permission)
				}
				for i, place := range places {
					expected := slices.Contains(oracle.Sets[fixture.Grants[i]], permission)
					if p.Can(place, permission) != expected {
						t.Errorf("scope %+v permission %s: want %t", place, permission, expected)
					}
				}
			}
			for i, expected := range fixture.Projects {
				if id := int64(i + 1); p.VisibleProject(id) != expected {
					t.Errorf("navigation for project %d: want %t", id, expected)
				}
			}
		})
	}
}
