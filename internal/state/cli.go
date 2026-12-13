// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
)

// Some operator snapshots only have the inventory tables. Never treat a
// missing optional table as evidence of zero resources, or follow a view.
func (s *Store) optionalTable(ctx context.Context, name string) (bool, error) {
	var kind string
	err := s.db.QueryRowContext(ctx,
		"SELECT type FROM pragma_table_list WHERE schema='main' AND name=?", name).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, readError(ctx, err)
	}
	if kind != "table" {
		return false, ErrSchema
	}
	return true, nil
}

// CLIInventory indexes counts by the selected owner's numeric ID. Membership
// is an aggregate only, never used to decide what an operator can see.
type CLIInventory struct {
	apps, sites, databases, schedules, members map[int64]int
}

func count(index map[int64]int, id int64) *int {
	if index == nil {
		return nil
	}
	n := index[id]
	return &n
}

func (i CLIInventory) Members(teamID int64) *int { return count(i.members, teamID) }

func (i CLIInventory) Resources(id int64) map[string]*int {
	return map[string]*int{
		"apps": count(i.apps, id), "sites": count(i.sites, id),
		"databases": count(i.databases, id), "backup_schedules": count(i.schedules, id),
	}
}

// InventoryCounts mirrors TeamStore.resource_counts but groups each table
// once rather than issuing a separate set of queries per displayed row.
func (s *Store) InventoryCounts(ctx context.Context, group string) (CLIInventory, error) {
	var inv CLIInventory
	var key, join string
	switch group {
	case "team":
		key, join = "p.team_id", " JOIN projects AS p ON p.id=r.project_id"
	case "project":
		key = "r.project_id"
	case "environment":
		key = "r.environment_id"
	default:
		return inv, ErrInvalidFilter
	}
	for _, source := range []struct {
		table string
		index *map[int64]int
	}{
		{"apps", &inv.apps}, {"sites", &inv.sites}, {"databases", &inv.databases},
		{"backup_schedules", &inv.schedules}, {"team_members", &inv.members},
	} {
		if source.table == "team_members" && group != "team" {
			continue
		}
		ok, err := s.optionalTable(ctx, source.table)
		if err != nil {
			return CLIInventory{}, err
		}
		if !ok {
			continue
		}
		// All identifiers here are constants. No caller-supplied SQL.
		query := "SELECT " + key + ",count(*) FROM " + source.table + " AS r" + join + " WHERE " + key + " IS NOT NULL GROUP BY 1"
		if source.table == "team_members" {
			query = "SELECT team_id,count(*) FROM team_members GROUP BY team_id"
		}
		*source.index, err = s.groupCounts(ctx, query)
		if err != nil {
			return CLIInventory{}, err
		}
	}
	return inv, nil
}

func (s *Store) groupCounts(ctx context.Context, query string) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	result := make(map[int64]int)
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, readError(ctx, err)
		}
		result[id] = n
	}
	return result, readError(ctx, rows.Err())
}

type CLISite struct {
	Webserver  string `json:"webserver"`
	SSLEnabled bool   `json:"ssl_enabled"`
	ConfigPath string `json:"config_path"`
}

type CLIDatabase struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

// AppRelations returns the narrow projection used by 'status'. Never read
// database credentials, SSL keys, config files, or saved service commands.
func (s *Store) AppRelations(ctx context.Context, domain string) (*CLISite, []CLIDatabase, error) {
	key, err := NormalizeDomain(domain)
	if err != nil {
		return nil, nil, err
	}
	var site *CLISite
	hasSites, err := s.optionalTable(ctx, "sites")
	if err != nil {
		return nil, nil, err
	}
	if hasSites {
		const q = `SELECT s.webserver,s.ssl_enabled,s.config_path FROM sites AS s
		JOIN apps AS a ON a.id=s.app_id WHERE a.domain=? ORDER BY s.id LIMIT 1`
		var row CLISite
		err = s.db.QueryRowContext(ctx, q, key).Scan(&row.Webserver, &row.SSLEnabled, &row.ConfigPath)
		if err == nil {
			site = &row
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, readError(ctx, err)
		}
	}
	hasDatabases, err := s.optionalTable(ctx, "databases")
	if err != nil || !hasDatabases {
		return site, nil, err
	}
	const q = `SELECT d.engine,d.name FROM databases AS d JOIN apps AS a ON a.id=d.app_id
		WHERE a.domain=? ORDER BY d.created_at DESC,d.id`
	rows, err := s.db.QueryContext(ctx, q, key)
	if err != nil {
		return nil, nil, readError(ctx, err)
	}
	defer rows.Close()
	databases := []CLIDatabase{}
	for rows.Next() {
		var d CLIDatabase
		if err := rows.Scan(&d.Engine, &d.Name); err != nil {
			return nil, nil, readError(ctx, err)
		}
		databases = append(databases, d)
	}
	return site, databases, readError(ctx, rows.Err())
}
