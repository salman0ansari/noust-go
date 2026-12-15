// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import "context"

// Owners only accepts the original project demo, never a static profile
// with an inventory the project-only comparison would ignore.
func (p DemoPin) Owners(ctx context.Context) (DemoOwners, error) {
	result, err := p.graph(ctx, demoMark)
	return result.DemoOwners, err
}

// StaticOwners only accepts a sealed static demo. An ordinary installation,
// imported copy or project demo cannot stand in for an empty inventory.
func (p DemoPin) StaticOwners(ctx context.Context) (StaticOwners, error) {
	return p.graph(ctx, staticDemoMark)
}

// Copy one generation under the editor's nonblocking lock. Use the verified
// backup identical to the active selection. Do not reopen by pathname or
// consult a separate cache that could represent a different generation.
func (p DemoPin) graph(ctx context.Context, profile string) (StaticOwners, error) {
	if !p.Valid() || ctx.Err() != nil || (profile != demoMark && profile != staticDemoMark) {
		return StaticOwners{}, errDemo
	}
	dir, err := locked(p.Root)
	if err != nil {
		return StaticOwners{}, err
	}
	defer dir.Close()
	return p.graphLocked(ctx, profile)
}

// The matching root directory lock must be held for the entire call.
func (p DemoPin) graphLocked(ctx context.Context, profile string) (StaticOwners, error) {
	w := newWorkspace(p.Root)
	if err := w.readFor(ctx, profile); err != nil {
		return StaticOwners{}, err
	}
	if p.SHA256 != w.active || w.demo == nil {
		return StaticOwners{}, errPin
	}
	current, ok := w.demo.history[p.SHA256]
	if !ok || w.demo.static != (profile == staticDemoMark) || (!w.demo.static && len(current.apps) != 0) {
		return StaticOwners{}, errDemo
	}

	// The lineage verifier checks the immutable team IDs and slugs, each
	// production label, the parent links and every app + stored primary.
	teams := map[int64]string{1: "default", 2: "east"}
	result := StaticOwners{
		DemoOwners:   DemoOwners{Teams: map[string]bool{}, Projects: map[string][]string{}},
		Applications: make([]StaticIdentity, 0, len(current.apps)),
	}
	for _, slug := range teams {
		result.Teams[slug] = true
	}
	projects := make(map[int64]demoOwner, len(current.projects))
	for _, project := range current.projects {
		team, ok := teams[project.owner]
		if !ok {
			return StaticOwners{}, errDemo
		}
		key := team + "/" + project.slug
		if _, exists := result.Projects[key]; exists {
			return StaticOwners{}, errDemo
		}
		projects[project.id] = project
		result.Projects[key] = []string{}
	}
	environments := make(map[int64]demoOwner, len(current.environments))
	for _, environment := range current.environments {
		project, ok := projects[environment.owner]
		if !ok {
			return StaticOwners{}, errDemo
		}
		key := teams[project.owner] + "/" + project.slug
		result.Projects[key] = append(result.Projects[key], environment.slug)
		environments[environment.id] = environment
	}
	for _, app := range current.apps {
		project, ok := projects[app.ProjectID]
		env, found := environments[app.EnvironmentID]
		if !ok || !found || env.owner != app.ProjectID || app.AppType != "static" || !app.IsStatic ||
			app.Primary.Kind != "primary" || !app.Primary.Enabled || app.Primary.Domain != app.Domain {
			return StaticOwners{}, errDemo
		}
		result.Applications = append(result.Applications, StaticIdentity{
			Domain: app.Domain, Team: teams[project.owner], Project: project.slug, Environment: env.slug,
		})
	}
	if err := ctx.Err(); err != nil {
		return StaticOwners{}, err
	}
	return result, nil
}
