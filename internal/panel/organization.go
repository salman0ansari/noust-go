// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package panel

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

// Pure reference data from Noust 4.3.0: core/access/builtin.py, the permission
// and token preset catalogs, and web/api/teams.py:list_team_roles. The actual
// role rows still come from this operator's SQLite snapshot. These reference
// permissions are never applied to the viewer session.
//
//go:embed permissions.json
var permissionCatalog []byte

//go:embed team-roles.json
var teamRoles json.RawMessage

type roleCatalog struct {
	Roles             map[string][]string `json:"roles"`
	Permissions       map[string]string   `json:"permissions"`
	TokenPresets      json.RawMessage     `json:"token_presets"`
	TenantPermissions []string            `json:"tenant_permissions"`
	TokenNever        []string            `json:"token_never"`
}

type teamDetail struct {
	state.Team
	Resources map[string]*int `json:"resources"`
	Projects  int             `json:"projects"`
	Members   int             `json:"members"`
}

func (p *panel) organization(w http.ResponseWriter, r *http.Request, q url.Values) {
	if !p.available(w) {
		return
	}
	ctx := r.Context()
	switch r.URL.Path {
	case "/api/teams/roles":
		respond(w, 200, teamRoles)
		return
	case "/api/auth/roles":
		var catalog roleCatalog
		if err := json.Unmarshal(permissionCatalog, &catalog); err != nil {
			fail(w, 500, "internal", "Invalid role metadata")
			return
		}
		roles, err := p.db.RoleCatalog(ctx, catalog.Roles, catalog.Permissions)
		if err != nil {
			storeError(w, err)
			return
		}
		catalog.Roles = roles
		respond(w, 200, catalog)
		return
	case "/api/projects", "/api/environments":
		team, project := strings.TrimSpace(last(q, "team")), strings.TrimSpace(last(q, "project"))
		if r.URL.Path == "/api/projects" {
			rows := []state.Project{}
			if team != "" || !q.Has("team") {
				var err error
				rows, err = p.db.ListProjects(ctx, team)
				if err != nil {
					storeError(w, err)
					return
				}
			}
			respond(w, 200, map[string]any{"projects": rows, "total": len(rows)})
			return
		}
		rows := []state.Environment{}
		if (team != "" || !q.Has("team")) && (project != "" || !q.Has("project")) {
			var err error
			rows, err = p.db.ListEnvironments(ctx, team, project)
			if err != nil {
				storeError(w, err)
				return
			}
		}
		respond(w, 200, map[string]any{"environments": rows, "total": len(rows)})
		return
	}
	teams, err := p.db.ListTeams(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	switch r.URL.Path {
	case "/api/teams":
		respond(w, 200, map[string]any{"teams": teams, "total": len(teams)})
	case "/api/teams/mine":
		respond(w, 200, map[string]any{"teams": teams, "active": nil, "sees_all": true})
	default:
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/teams/"), "/")
		for _, team := range teams {
			if strings.ToLower(strings.TrimSpace(parts[0])) == team.Slug {
				p.team(w, r, team, parts[1:])
				return
			}
		}
		notFound(w)
	}
}

func (p *panel) team(w http.ResponseWriter, r *http.Request, team state.Team, rest []string) {
	if len(rest) != 0 && rest[0] != "projects" {
		notFound(w)
		return
	}
	ctx := r.Context()
	projects, err := p.db.ListProjects(ctx, team.Slug)
	if err != nil {
		storeError(w, err)
		return
	}
	switch {
	case len(rest) == 0:
		counts, err := p.db.InventoryCounts(ctx, "team")
		if err != nil {
			storeError(w, err)
			return
		}
		resources, members := counts.Resources(team.ID), counts.Members(team.ID)
		if members == nil {
			storeError(w, state.ErrSchema)
			return
		}
		for _, n := range resources {
			if n == nil {
				storeError(w, state.ErrSchema)
				return
			}
		}
		respond(w, 200, teamDetail{Team: team, Projects: len(projects), Resources: resources, Members: *members})
		return
	case len(rest) == 1:
		respond(w, 200, map[string]any{"projects": projects, "total": len(projects)})
		return
	case len(rest) == 3 && rest[2] == "environments":
		for _, project := range projects {
			if strings.ToLower(strings.TrimSpace(rest[1])) != project.Slug {
				continue
			}
			envs, err := p.db.ListEnvironments(ctx, team.Slug, project.Slug)
			if err != nil {
				storeError(w, err)
				return
			}
			respond(w, 200, map[string]any{"environments": envs, "total": len(envs)})
			return
		}
	}
	notFound(w)
}
