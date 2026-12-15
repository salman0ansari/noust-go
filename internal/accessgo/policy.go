// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package accessgo models Noust account permission and placement decisions
// in isolation. It does not authenticate callers or authorize live operations.
// Inputs must be freshly resolved, trusted rows from one consistent revision;
// never construct them from a request, token claims or a viewer backup.
package accessgo

import "errors"

type Kind string

const (
	Team        Kind = "team"
	Project     Kind = "project"
	Environment Kind = "environment"
)

// Scope is the most specific known placement. IDs may overlap across kinds.
// The zero value is invalid and never means "the whole instance".
type Scope struct {
	Kind Kind
	ID   int64
}

// Hierarchy supplies the authoritative parent relationships. A caller
// cannot combine an unrelated project and team in a single query.
type Hierarchy struct {
	Teams              []int64
	ProjectTeam        map[int64]int64
	EnvironmentProject map[int64]int64
}

// Binding represents a scoped role, not a credential. Built-in team roles
// are memberships, not entries in the bindings table.
type Binding struct {
	AccountID int64
	Scope     Scope
	Role      string
}

// Account is one active account and its current assignments. Roles is the
// resolved account_roles list, not the legacy accounts.role display mirror.
type Account struct {
	ID          int64
	Status      string // effective account status, after any lockout decision
	Roles       []string
	Memberships map[int64]string // team ID to built-in team role
	Bindings    []Binding
}

// Policy is immutable once built, safe for concurrent reads. Its zero
// value denies every question. Recompute it on the next request.
type Policy struct {
	instance   mask
	wide       bool
	parents    map[Scope]Scope
	grants     map[Scope]mask
	navigation map[int64]bool
}

// ErrInvalidPolicy intentionally omits account, role and resource identifiers.
var ErrInvalidPolicy = errors.New("incomplete or invalid access policy")

func (h Hierarchy) index() (map[Scope]Scope, bool) {
	parents := make(map[Scope]Scope)
	for _, id := range h.Teams {
		s := Scope{Team, id}
		if _, exists := parents[s]; id <= 0 || exists {
			return nil, false
		}
		parents[s] = Scope{}
	}
	for id, teamID := range h.ProjectTeam {
		parent := Scope{Team, teamID}
		if _, exists := parents[parent]; id <= 0 || !exists {
			return nil, false
		}
		parents[Scope{Project, id}] = parent
	}
	for id, projectID := range h.EnvironmentProject {
		parent := Scope{Project, projectID}
		if _, exists := parents[parent]; id <= 0 || !exists {
			return nil, false
		}
		parents[Scope{Environment, id}] = parent
	}
	return parents, true
}

// Compile resolves an account's instance roles and separately its grants at
// each resource. This models existing assignments, not role admission, updates
// or separation-of-duties review. All failures return a denying zero policy.
func Compile(account Account, roles []Role, h Hierarchy) (Policy, error) {
	if account.ID <= 0 || account.Status != "active" || len(account.Roles) == 0 {
		return Policy{}, ErrInvalidPolicy
	}
	table := make(map[string]mask)
	for _, r := range roles {
		held, valid := r.resolve()
		if _, duplicate := table[r.Name]; !valid || duplicate {
			return Policy{}, ErrInvalidPolicy
		}
		table[r.Name] = held
	}
	parents, ok := h.index()
	if !ok {
		return Policy{}, ErrInvalidPolicy
	}
	p := Policy{parents: parents, grants: make(map[Scope]mask), navigation: make(map[int64]bool)}
	for _, role := range account.Roles {
		held, exists := table[role]
		if !exists {
			return Policy{}, ErrInvalidPolicy
		}
		p.instance |= held
		switch role {
		case "security", "auditor":
			if len(account.Memberships) != 0 || len(account.Bindings) != 0 {
				return Policy{}, ErrInvalidPolicy
			}
			p.wide = true
		case "admin", "owner":
			p.wide = true
		}
	}
	for id, name := range account.Memberships {
		s := Scope{Team, id}
		held, builtin := team[name]
		if _, exists := parents[s]; !exists || !builtin {
			return Policy{}, ErrInvalidPolicy
		}
		p.grants[s] = held
	}
	// One access_bindings row per account and scope. A membership
	// and a custom team binding can coexist and contribute independently.
	bound := make(map[Scope]bool)
	for _, b := range account.Bindings {
		parent, exists := parents[b.Scope]
		if !exists || b.AccountID != account.ID || bound[b.Scope] {
			return Policy{}, ErrInvalidPolicy
		}
		bound[b.Scope] = true
		held, builtin := team[b.Role]
		if builtin {
			if b.Scope.Kind == Team || b.Role == "owner" {
				return Policy{}, ErrInvalidPolicy
			}
		} else {
			if _, instanceOnly := seeded[b.Role]; instanceOnly {
				return Policy{}, ErrInvalidPolicy
			}
			ceiling := tenant
			if b.Scope.Kind == Team {
				ceiling |= bits[TeamsManage]
			}
			held = table[b.Role] & ceiling
			if held&^bits[Self] == 0 {
				return Policy{}, ErrInvalidPolicy
			}
		}
		p.grants[b.Scope] |= held
		if b.Scope.Kind == Environment {
			p.navigation[parent.ID] = true
		}
	}
	return p, nil
}

// CanInstance checks only an instance permission, never a union across tenants.
// Do not use this method for a resource with absent or unresolved ownership.
func (p Policy) CanInstance(permission Permission) bool {
	return p.instance&bits[permission] != 0
}

// at resolves visibility BEFORE adding the instance floor. An operator
// does not see a team's resources solely by holding apps.deploy globally.
func (p Policy) at(s Scope) (mask, bool) {
	if _, exists := p.parents[s]; !exists {
		return 0, false
	}
	held, visible := p.instance, p.wide
	for ; s.ID != 0; s = p.parents[s] {
		if grant, ok := p.grants[s]; ok {
			held |= grant
			visible = true
		}
	}
	return held, visible
}

// Can checks a supported permission at a known concrete placement. It is
// not a substitute for authentication, method or operation-specific checks.
func (p Policy) Can(s Scope, permission Permission) bool {
	held, visible := p.at(s)
	return visible && held&bits[permission] != 0
}

// VisibleProject is for navigation ONLY. A parent project may be shown to
// find one environment without granting access to the rest of that project.
func (p Policy) VisibleProject(id int64) bool {
	_, visible := p.at(Scope{Project, id})
	return visible || p.navigation[id]
}
