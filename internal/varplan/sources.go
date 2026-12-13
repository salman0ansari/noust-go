// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package varplan

import (
	"regexp"
	"slices"
)

var (
	domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
	nameRE   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

func validName(name string) bool {
	return len(name) <= MaxNameBytes && nameRE.MatchString(name)
}

func appName(name string) bool {
	switch name {
	case "NOUST_URL", "NOUST_DOMAIN", "NOUST_BRANCH", "NOUST_COMMIT", "NOUST_RELEASE", "NOUST_PR_NUMBER", "NOUST_PREVIEW_OF":
		return false
	}
	return validName(name)
}

func (s Subject) valid() bool {
	const maxID = 1<<53 - 1
	return len(s.Domain) <= 253 && domainRE.MatchString(s.Domain) &&
		s.AppID > 0 && s.AppID <= maxID && s.TeamID >= 0 && s.TeamID <= maxID &&
		s.ProjectID >= 0 && s.ProjectID <= maxID && s.EnvironmentID >= 0 && s.EnvironmentID <= maxID &&
		(s.ProjectID == 0) == (s.TeamID == 0) && (s.EnvironmentID == 0 || s.ProjectID != 0)
}

func (s Subject) owner(scope Scope) (int64, bool) {
	switch scope {
	case Server:
		return 0, true
	case Team:
		return s.TeamID, s.TeamID != 0
	case Project:
		return s.ProjectID, s.ProjectID != 0
	case Environment:
		return s.EnvironmentID, s.EnvironmentID != 0
	case App:
		return s.AppID, true
	default:
		return 0, false
	}
}

// The second result distinguishes a known field not yet available from a typo.
func (f Fields) field(name string) (known, available bool) {
	switch name {
	case "DOMAIN", "URL", "HOST":
		return true, true
	case "BRANCH":
		return true, f.Branch
	case "COMMIT":
		return true, f.Commit
	case "RELEASE":
		return true, f.Release
	case "PORT":
		return true, f.Port
	case "PREVIEW_OF":
		return true, f.PreviewOf
	case "PR_NUMBER":
		return true, f.PRNumber
	default:
		return false, false
	}
}

func (s Source) valid(desired bool) bool {
	switch s.Kind {
	case Literal, Retain:
		return (s.Kind != Retain || desired) && s.Scope == "" && s.Name == ""
	case Reference:
		switch s.Scope {
		case Server, Team, Project, Environment:
			return validName(s.Name)
		case App:
			known, _ := Fields{}.field(s.Name)
			return known
		}
	}
	return false
}

func sharedIndex(f Fixture) (map[Origin]Source, error) {
	count := make(map[Scope]int)
	records := make(map[Origin]Source, len(f.Shared))
	for _, r := range f.Shared {
		owner, ok := f.Subject.owner(r.Scope)
		if !ok || r.Scope == App || owner != r.Owner {
			return nil, ErrScope
		}
		if !validName(r.Name) || !r.Source.valid(false) || !r.Audience.valid() {
			return nil, ErrInvalid
		}
		key := Origin{r.Scope, r.Owner, r.Name}
		if _, found := records[key]; found {
			return nil, ErrDuplicate
		}
		count[r.Scope]++
		if count[r.Scope] > MaxVariables {
			return nil, ErrLimit
		}
		// Shared audience is not an ambient app default. Resolver._shared_value
		// follows the referenced definition; the consuming app owns its audience.
		records[key] = r.Source
	}
	return records, nil
}

// A binding is either a literal or a chain, never a branching expression.
// MAX_DEPTH counts shared links; an app field is a terminal, not a shared link.
func trace(f Fixture, shared map[Origin]Source, src Source) ([]Origin, error) {
	path := []Origin{}
	for src.Kind == Reference {
		owner, ok := f.Subject.owner(src.Scope)
		if !ok {
			return nil, ErrScope
		}
		key := Origin{src.Scope, owner, src.Name}
		if src.Scope == App {
			if _, available := f.Fields.field(src.Name); !available {
				return nil, ErrMissing
			}
			return append(path, key), nil
		}
		if slices.Contains(path, key) {
			return nil, ErrCycle
		}
		next, ok := shared[key]
		if !ok {
			return nil, ErrMissing
		}
		if len(path) >= MaxDepth {
			return nil, ErrDepth
		}
		path = append(path, key)
		src = next
	}
	return path, nil
}
