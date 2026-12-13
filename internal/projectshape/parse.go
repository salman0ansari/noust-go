// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package projectshape validates explicit creation requests for a disposable
// inventory copy. It cannot read a store, resolve an owner or commit changes.
package projectshape

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A project starts with this environment in the same transaction.
// See core/teams/model.py and TeamStore._insert_project.
const (
	ProductionSlug = "production"
	ProductionName = "Production"
)

// ErrInvalid never includes caller-supplied values.
var ErrInvalid = errors.New("invalid project or environment creation arguments")

// Creation is normalized input, not proof of ownership or permission.
// Kind is project or environment. Project is the parent slug for an
// environment and is always empty when creating a project.
type Creation struct {
	Kind, Team, Project, Slug, Name string
}

var slug = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)

// Check ASCII before case folding: a Unicode look-alike must never select
// another owner. Only ordinary surrounding spaces are allowed in selectors.
func selector(value string) string {
	value = strings.Trim(value, " ")
	if len(value) == 0 || len(value) > 40 {
		return ""
	}
	for i := 0; i < len(value); i++ {
		if value[i] > unicode.MaxASCII {
			return ""
		}
	}
	value = strings.ToLower(value)
	if !slug.MatchString(value) {
		return ""
	}
	return value
}

// Parse accepts project create NAME --team TEAM --slug SLUG, or environment
// create NAME --team TEAM --project PROJECT --slug SLUG. Flags after NAME
// may be reordered. Unlike the upstream CLI this never chooses a default
// team/project, synthesizes a slug or replaces an empty display name.
func Parse(args []string) (Creation, error) {
	project := len(args) == 7 && args[0] == "project"
	environment := len(args) == 9 && args[0] == "environment"
	if (!project && !environment) || args[1] != "create" {
		return Creation{}, ErrInvalid
	}
	raw := args[2]
	if !utf8.ValidString(raw) || strings.IndexFunc(raw, func(r rune) bool { return !unicode.IsGraphic(r) }) >= 0 {
		return Creation{}, ErrInvalid
	}
	c := Creation{Kind: args[0], Name: strings.TrimSpace(raw)}
	if c.Name == "" || strings.HasPrefix(c.Name, "-") || utf8.RuneCountInString(c.Name) > 80 {
		return Creation{}, ErrInvalid
	}
	// The required argument count plus unique, kind-specific flags
	// means every selector must be present exactly once.
	for i := 3; i < len(args); i += 2 {
		v := selector(args[i+1])
		if v == "" {
			return Creation{}, ErrInvalid
		}
		switch {
		case args[i] == "--team" && c.Team == "":
			c.Team = v
		case args[i] == "--project" && c.Kind == "environment" && c.Project == "":
			c.Project = v
		case args[i] == "--slug" && c.Slug == "":
			c.Slug = v
		default:
			return Creation{}, ErrInvalid
		}
	}
	return c, nil
}
