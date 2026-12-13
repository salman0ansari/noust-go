// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import "context"

// Owners copies the requested point-in-time graph while holding the same
// nonblocking lock as the editor. No transaction is opened for writing.
// Never fall back to an empty or imported inventory when validation fails.
func (p DemoPin) Owners(ctx context.Context) (DemoOwners, error) {
	if !p.Valid() || ctx.Err() != nil {
		return DemoOwners{}, errDemo
	}
	dir, err := locked(p.Root)
	if err != nil {
		return DemoOwners{}, err
	}
	defer dir.Close()
	w := newWorkspace(p.Root)
	if err = w.readFor(ctx, true); err != nil {
		return DemoOwners{}, err
	}
	if p.SHA256 != w.active || w.demo == nil {
		return DemoOwners{}, errPin
	}
	current, ok := w.demo.history[p.SHA256]
	if !ok {
		return DemoOwners{}, errDemo
	}

	// demoInventory has verified both immutable team IDs and slugs, every
	// project's production label, all parent links and zero resource rows.
	// Use only the verified backup whose bytes equal the active selection.
	// Do not reopen an input path or consult a stale CLI/controller cache.
	teams := map[int64]string{1: "default", 2: "east"}
	result := DemoOwners{Teams: map[string]bool{}, Projects: map[string][]string{}}
	for _, slug := range teams {
		result.Teams[slug] = true
	}
	byID := make(map[int64]string, len(current.projects))
	for _, project := range current.projects {
		owner, ok := teams[project.owner]
		if !ok {
			return DemoOwners{}, errDemo
		}
		key := owner + "/" + project.slug
		if _, exists := result.Projects[key]; exists {
			return DemoOwners{}, errDemo
		}
		byID[project.id] = key
		result.Projects[key] = []string{}
	}
	for _, environment := range current.environments {
		key, ok := byID[environment.owner]
		if !ok {
			return DemoOwners{}, errDemo
		}
		result.Projects[key] = append(result.Projects[key], environment.slug)
	}
	if err := ctx.Err(); err != nil {
		return DemoOwners{}, err
	}
	return result, nil
}
