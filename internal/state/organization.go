// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"encoding/json"
	"math"
	"strings"
)

// The snapshot operator sees all teams, but is not a member of any of them.
// Never infer account permissions from an ownership label in the snapshot.
type Team struct {
	ID        int64   `json:"id"`
	Slug      string  `json:"slug"`
	Name      string  `json:"name"`
	Role      *string `json:"role"`
	CreatedAt float64 `json:"created_at"`
	CreatedBy *string `json:"created_by"`
}

type Project struct {
	TeamID       int64    `json:"-"`
	ID           int64    `json:"id"`
	Team         string   `json:"team"`
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	Environments []string `json:"environments"`
	CreatedAt    float64  `json:"created_at"`
	CreatedBy    *string  `json:"created_by"`
}

type Environment struct {
	ProjectID int64   `json:"-"`
	ID        int64   `json:"id"`
	Team      string  `json:"team"`
	Project   string  `json:"project"`
	Slug      string  `json:"slug"`
	Name      string  `json:"name"`
	CreatedAt float64 `json:"created_at"`
	CreatedBy *string `json:"created_by"`
}

func (s *Store) ListTeams(ctx context.Context) ([]Team, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,slug,name,created_at,created_by FROM teams ORDER BY name,id")
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	teams := []Team{}
	for rows.Next() {
		var t Team
		if err := rows.Scan(&t.ID, &t.Slug, &t.Name, &t.CreatedAt, &t.CreatedBy); err != nil {
			return nil, readError(ctx, err)
		}
		if math.IsInf(t.CreatedAt, 0) || math.IsNaN(t.CreatedAt) {
			return nil, ErrRead
		}
		teams = append(teams, t)
	}
	return teams, readError(ctx, rows.Err())
}

// ListProjects returns the inventory in Python's order; an empty team means all.
func (s *Store) ListProjects(ctx context.Context, team string) ([]Project, error) {
	const query = `SELECT p.id,p.team_id,t.slug,p.slug,p.name,p.created_at,p.created_by,
        (SELECT json_group_array(slug) FROM (
            SELECT e.slug FROM environments AS e WHERE e.project_id=p.id ORDER BY e.name,e.id
        ))
        FROM projects AS p JOIN teams AS t ON t.id=p.team_id
        WHERE ?1='' OR t.slug=?1 ORDER BY t.name,p.name,p.id`
	rows, err := s.db.QueryContext(ctx, query, strings.ToLower(strings.TrimSpace(team)))
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	projects := []Project{}
	for rows.Next() {
		var p Project
		var envs []byte
		if err := rows.Scan(&p.ID, &p.TeamID, &p.Team, &p.Slug, &p.Name, &p.CreatedAt, &p.CreatedBy, &envs); err != nil {
			return nil, readError(ctx, err)
		}
		if math.IsInf(p.CreatedAt, 0) || math.IsNaN(p.CreatedAt) || json.Unmarshal(envs, &p.Environments) != nil {
			return nil, ErrRead
		}
		projects = append(projects, p)
	}
	return projects, readError(ctx, rows.Err())
}

// ListEnvironments permits independent team and project filters.
func (s *Store) ListEnvironments(ctx context.Context, team, project string) ([]Environment, error) {
	const query = `SELECT e.id,e.project_id,t.slug,p.slug,e.slug,e.name,e.created_at,e.created_by
        FROM environments AS e JOIN projects AS p ON p.id=e.project_id JOIN teams AS t ON t.id=p.team_id
        WHERE (?1='' OR t.slug=?1) AND (?2='' OR p.slug=?2)
        ORDER BY t.name,p.name,e.name,e.id`
	rows, err := s.db.QueryContext(ctx, query, strings.ToLower(strings.TrimSpace(team)), strings.ToLower(strings.TrimSpace(project)))
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	envs := []Environment{}
	for rows.Next() {
		var e Environment
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.Team, &e.Project, &e.Slug, &e.Name, &e.CreatedAt, &e.CreatedBy); err != nil {
			return nil, readError(ctx, err)
		}
		if math.IsInf(e.CreatedAt, 0) || math.IsNaN(e.CreatedAt) {
			return nil, ErrRead
		}
		envs = append(envs, e)
	}
	return envs, readError(ctx, rows.Err())
}
