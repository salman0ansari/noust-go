// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package accessgo

import (
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
)

func fixtures() (Account, []Role, Hierarchy) {
	a := Account{ID: 12, Status: "active", Roles: []string{"viewer"}}
	roles := []Role{
		{Name: "viewer", Kind: "seeded"}, {Name: "operator", Kind: "seeded"},
		{Name: "security", Kind: "seeded"}, {Name: "auditor", Kind: "seeded"},
		{Name: "admin", Kind: "seeded"}, {Name: "owner", Kind: "protected"},
		{Name: "shipping", Kind: "custom", Stored: []Permission{Self, AppsDeploy, ServerManage, TeamsManage}},
		{Name: "archives", Kind: "custom", Stored: []Permission{Self, BackupsManage}},
		{Name: "observer", Kind: "custom", Stored: []Permission{Self, AppsRead}},
		{Name: "metrics", Kind: "custom", Stored: []Permission{Self, ServerRead}},
	}
	// Every kind deliberately reuses ID 1. An untyped ID lookup would
	// leak an environment-only role into the project or team.
	h := Hierarchy{
		Teams:              []int64{1, 2, 3},
		ProjectTeam:        map[int64]int64{1: 1, 2: 1, 3: 2, 4: 3},
		EnvironmentProject: map[int64]int64{1: 1, 2: 1, 3: 2, 4: 3, 5: 4},
	}
	return a, roles, h
}

func mustPolicy(t *testing.T, a Account, roles []Role, h Hierarchy) Policy {
	t.Helper()
	p, err := Compile(a, roles, h)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReferenceCatalog(t *testing.T) {
	// Check the independently bundled upstream panel metadata. It is not
	// imported into runtime policy and cannot grant viewer permissions.
	var catalog struct {
		Roles       map[string][]Permission
		Permissions map[Permission]string
		Tenant      []Permission `json:"tenant_permissions"`
	}
	var teamTable struct {
		Roles []struct {
			Role        string
			Permissions []Permission
		}
	}
	for path, value := range map[string]any{
		"../panel/permissions.json": &catalog, "../panel/team-roles.json": &teamTable,
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, value); err != nil {
			t.Fatal(err)
		}
	}
	names := Permissions()
	if len(names) != 34 || len(catalog.Permissions) != len(names) || len(catalog.Roles) != 6 || len(teamTable.Roles) != 4 {
		t.Fatal("unexpected 4.3 catalog shape")
	}
	for _, name := range names {
		if bits[name] == 0 || catalog.Permissions[name] == "" || (tenant&bits[name] != 0) != slices.Contains(catalog.Tenant, name) {
			t.Fatalf("unexpected permission or tenant ceiling: %q", name)
		}
	}
	a, roles, h := fixtures()
	for name, expected := range catalog.Roles {
		a.Roles = []string{name}
		p := mustPolicy(t, a, roles, h)
		for _, permission := range names {
			if p.CanInstance(permission) != slices.Contains(expected, permission) {
				t.Errorf("instance %s %s", name, permission)
			}
		}
	}
	for _, reference := range teamTable.Roles {
		held, ok := team[reference.Role]
		if !ok {
			t.Fatal("unknown team role")
		}
		for _, permission := range names {
			if (held&bits[permission] != 0) != slices.Contains(reference.Permissions, permission) {
				t.Errorf("team %s %s", reference.Role, permission)
			}
		}
	}
}

func TestOnlyEnvironment(t *testing.T) {
	a, roles, h := fixtures()
	a.Bindings = []Binding{{a.ID, Scope{Environment, 1}, "admin"}}
	p := mustPolicy(t, a, roles, h)
	if !p.VisibleProject(1) || p.VisibleProject(2) || p.VisibleProject(99) || !p.Can(Scope{Environment, 1}, AppsManage) {
		t.Fatal("missing environment grant or unexpected project navigation")
	}
	for _, place := range []Scope{{Team, 1}, {Project, 1}, {Environment, 2}, {Environment, 3}, {Team, 2}} {
		if p.Can(place, AppsRead) {
			t.Fatalf("unrelated resource %+v", place)
		}
	}
	if p.CanInstance(AppsManage) || p.Can(Scope{Environment, 1}, TeamsManage) {
		t.Fatal("narrow grant escaped its ceiling")
	}
}

func TestSeededEditsAreNotTeamEdits(t *testing.T) {
	a, roles, h := fixtures()
	a.Roles = []string{"operator", "observer"}
	roles[1].Edited = true
	roles[1].Stored = []Permission{Self, DatabasesRead}
	a.Memberships = map[int64]string{1: "operator", 2: "viewer"}
	p := mustPolicy(t, a, roles, h)
	if p.CanInstance(AppsDeploy) || !p.CanInstance(AppsRead) || !p.CanInstance(DatabasesRead) ||
		!p.Can(Scope{Environment, 1}, AppsDeploy) || p.Can(Scope{Team, 2}, AppsDeploy) || p.Can(Scope{Team, 3}, AppsRead) {
		t.Fatal("instance edits, team grants or resource visibility crossed scopes")
	}
	roles[1].Edited = false
	p = mustPolicy(t, a, roles, h)
	if !p.Can(Scope{Team, 2}, AppsDeploy) || p.Can(Scope{Team, 3}, AppsDeploy) {
		t.Fatal("the operator floor applies only at a reachable placement")
	}
}

func TestCeilingsAndRevocation(t *testing.T) {
	a, roles, h := fixtures()
	a.Memberships = map[int64]string{1: "viewer"}
	a.Bindings = []Binding{
		{a.ID, Scope{Team, 1}, "shipping"},
		{a.ID, Scope{Project, 3}, "shipping"},
		{a.ID, Scope{Environment, 4}, "archives"},
	}
	p := mustPolicy(t, a, roles, h)
	if !p.Can(Scope{Team, 1}, TeamsManage) || p.Can(Scope{Project, 3}, TeamsManage) ||
		!p.Can(Scope{Environment, 4}, AppsDeploy) || !p.Can(Scope{Environment, 4}, BackupsManage) ||
		p.Can(Scope{Project, 3}, BackupsManage) || p.Can(Scope{Project, 1}, ServerManage) ||
		p.Can(Scope{Environment, 4}, ServerManage) || p.CanInstance(ServerManage) {
		t.Fatal("scoped permissions not independently bounded and unioned")
	}
	a.Bindings = nil
	a.Memberships[1] = "admin"
	h.EnvironmentProject[4] = 2
	roles[6].Stored[1] = ServerTerminal
	if !p.Can(Scope{Environment, 4}, BackupsManage) || p.Can(Scope{Team, 1}, AppsManage) {
		t.Fatal("mutating input changed an existing decision")
	}
	q := mustPolicy(t, a, roles, h)
	if q.Can(Scope{Project, 3}, AppsRead) || q.Can(Scope{Environment, 4}, TeamsManage) || !q.Can(Scope{Team, 1}, AppsManage) {
		t.Fatal("next compilation did not respect replacement state")
	}
}

func TestFailClosed(t *testing.T) {
	for name, alter := range map[string]func(*Account, *[]Role, *Hierarchy){
		"inactive":           func(a *Account, _ *[]Role, _ *Hierarchy) { a.Status = "disabled" },
		"locked":             func(a *Account, _ *[]Role, _ *Hierarchy) { a.Status = "locked" },
		"invited":            func(a *Account, _ *[]Role, _ *Hierarchy) { a.Status = "invited" },
		"absent":             func(a *Account, _ *[]Role, _ *Hierarchy) { a.ID = 0 },
		"empty":              func(a *Account, _ *[]Role, _ *Hierarchy) { a.Roles = nil },
		"unknown":            func(a *Account, _ *[]Role, _ *Hierarchy) { a.Roles = []string{"admin", "missing"} },
		"duplicate":          func(_ *Account, r *[]Role, _ *Hierarchy) { *r = append(*r, (*r)[0]) },
		"custom reserved":    func(_ *Account, r *[]Role, _ *Hierarchy) { (*r)[5].Kind = "custom" },
		"malformed role":     func(_ *Account, r *[]Role, _ *Hierarchy) { (*r)[6].Name = "New Role" },
		"malformed seed":     func(_ *Account, r *[]Role, _ *Hierarchy) { (*r)[4].Edited = true },
		"unknown permission": func(_ *Account, r *[]Role, _ *Hierarchy) { (*r)[8].Stored = []Permission{Self, "apps.*"} },
		"self only":          func(_ *Account, r *[]Role, _ *Hierarchy) { (*r)[8].Stored = []Permission{Self} },
		"invalid ancestry":   func(_ *Account, _ *[]Role, h *Hierarchy) { h.EnvironmentProject[4] = 99 },
		"missing team":       func(_ *Account, _ *[]Role, h *Hierarchy) { h.ProjectTeam[2] = 0 },
		"duplicate team":     func(_ *Account, _ *[]Role, h *Hierarchy) { h.Teams = append(h.Teams, 1) },
		"bad membership":     func(a *Account, _ *[]Role, _ *Hierarchy) { a.Memberships = map[int64]string{1: "security"} },
		"instance only": func(a *Account, _ *[]Role, _ *Hierarchy) {
			a.Roles = []string{"auditor"}
			a.Memberships = map[int64]string{1: "viewer"}
		},
		"wrong account":        func(a *Account, _ *[]Role, _ *Hierarchy) { a.Bindings = []Binding{{17, Scope{Project, 1}, "admin"}} },
		"owner at project":     func(a *Account, _ *[]Role, _ *Hierarchy) { a.Bindings = []Binding{{12, Scope{Project, 1}, "owner"}} },
		"unknown project":      func(a *Account, _ *[]Role, _ *Hierarchy) { a.Bindings = []Binding{{12, Scope{Project, 99}, "admin"}} },
		"no tenant permission": func(a *Account, _ *[]Role, _ *Hierarchy) { a.Bindings = []Binding{{12, Scope{Project, 1}, "metrics"}} },
		"unknown kind":         func(a *Account, _ *[]Role, _ *Hierarchy) { a.Bindings = []Binding{{12, Scope{"unknown", 1}, "admin"}} },
		"duplicate binding": func(a *Account, _ *[]Role, _ *Hierarchy) {
			a.Bindings = []Binding{{12, Scope{Project, 1}, "admin"}, {12, Scope{Project, 1}, "viewer"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, roles, h := fixtures()
			alter(&a, &roles, &h)
			p, err := Compile(a, roles, h)
			if err != ErrInvalidPolicy || p.CanInstance(Self) || p.Can(Scope{Team, 1}, Self) || p.VisibleProject(1) {
				t.Fatal("invalid snapshot did not fail closed")
			}
		})
	}
}

func TestUnknownRequestAndConcurrentReads(t *testing.T) {
	a, roles, h := fixtures()
	a.Roles = []string{"owner"}
	p := mustPolicy(t, a, roles, h)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			names := Permissions()
			names[0] = "public"
			for range 100 {
				if !p.Can(Scope{Project, 3}, AppsRead) || p.Can(Scope{}, AppsRead) ||
					p.Can(Scope{Project, 99}, AppsRead) || p.Can(Scope{Environment, 1}, "public") ||
					p.CanInstance("unknown") || p.CanInstance("") || p.CanInstance(" APPS.READ ") {
					t.Error("unrecognized scope or permission")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestMalformedCatalogAndBindingKinds(t *testing.T) {
	for name, role := range map[string]Role{
		"renamed protected":    {Name: "operator", Kind: "protected"},
		"edited owner":         {Name: "owner", Kind: "protected", Edited: true},
		"unknown seed":         {Name: "designer", Kind: "seeded"},
		"unknown kind":         {Name: "viewer", Kind: "legacy"},
		"missing self":         {Name: "custom", Kind: "custom", Stored: []Permission{AppsRead}},
		"duplicate permission": {Name: "custom", Kind: "custom", Stored: []Permission{Self, AppsRead, AppsRead}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := role.resolve(); ok {
				t.Fatal("invalid catalog row accepted")
			}
		})
	}
	for _, b := range []Binding{
		{12, Scope{Team, 1}, "operator"},
		{12, Scope{Environment, 1}, "security"},
		{12, Scope{Project, 1}, "unknown"},
		{12, Scope{"instance", 0}, "shipping"},
	} {
		a, roles, h := fixtures()
		a.Bindings = []Binding{b}
		if p, err := Compile(a, roles, h); err != ErrInvalidPolicy || p.CanInstance(Self) {
			t.Fatalf("invalid scoped assignment %+v", b)
		}
	}
}
