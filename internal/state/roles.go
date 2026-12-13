// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"encoding/json"
	"slices"
)

// RoleCatalog resolves the 4.3 reference catalog for display only. Never use a
// role copied from an operator's backup to grant access to this process.
// In particular this method will not seed missing rows, unlike the Python
// application's live RoleStore.
func (s *Store) RoleCatalog(ctx context.Context, shipped map[string][]string, known map[string]string) (map[string][]string, error) {
	var valid bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_list WHERE schema='main' AND name='roles' AND type='table')`).Scan(&valid); err != nil {
		return nil, readError(ctx, err)
	}
	if !valid {
		return nil, ErrSchema
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name,kind,permissions,edited FROM roles ORDER BY name`)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	catalog := make(map[string][]string)
	for rows.Next() {
		var name, kind, data string
		var edited bool
		if err := rows.Scan(&name, &kind, &data, &edited); err != nil {
			return nil, readError(ctx, err)
		}
		switch {
		case kind == "protected" && name == "owner":
			catalog[name] = shipped["owner"]
		case kind == "seeded" && !edited && shipped[name] != nil:
			catalog[name] = shipped[name]
		case kind == "custom" || kind == "seeded":
			var permissions []string
			selected := []string{}
			if json.Unmarshal([]byte(data), &permissions) == nil {
				for _, p := range permissions {
					if _, exists := known[p]; exists {
						selected = append(selected, p)
					}
				}
			}
			slices.Sort(selected)
			catalog[name] = slices.Compact(selected)
		default:
			return nil, ErrSchema
		}
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return nil, err
	}
	if catalog["owner"] == nil {
		return nil, ErrSchema
	}
	return catalog, nil
}
