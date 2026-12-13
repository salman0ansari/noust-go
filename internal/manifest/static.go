// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import "strings"

// StaticAppsOnly reports whether a validated v1 document declares only
// explicitly scoped, source-free static app identities in reserved .test.
func (d *Document) StaticAppsOnly() bool { return d != nil && d.valid && d.staticOnly }

// Check key presence before discarding the raw document. Even a null source,
// empty env, or ssl:false is outside this read-only comparison.
func staticDeclarations(raw any, apps []application) bool {
	root, ok := raw.(map[string]any)
	if !ok || len(root) != 2 || len(apps) == 0 {
		return false
	}
	rows, ok := root["applications"].([]any)
	if !ok || len(rows) != len(apps) {
		return false
	}
	for i, app := range apps {
		row, ok := rows[i].(map[string]any)
		if !ok || len(row) != 5 || row["type"] != "static" ||
			!strings.HasSuffix(app.domain, ".test") || !exactSlug(row["domain"], app.domain) ||
			!exactSlug(row["team"], app.team) || !exactSlug(row["project"], app.project) ||
			!exactSlug(row["environment"], app.environment) {
			return false
		}
	}
	return true
}

// StaticInventory is a complete, already-authorized static-only demo
// generation. The caller verifies the app type, primary and numeric owners
// before projection; never filter a mixed or unverified store into this type.
// A nil collection means unavailable, not empty.
type StaticInventory struct {
	Teams        map[string]bool     // team slug -> true
	Projects     map[string][]string // team/project -> all environment slugs
	Applications []StaticApp         // one row per primary domain
}

// StaticApp has no source, path, variables, listener or runtime configuration.
type StaticApp struct {
	Domain, Team, Project, Environment string
}

// StaticPlan counts only declarations. The ordinary v1 preview (including
// names and possible move suggestions) stays private to the caller. Complete
// requires a match for every declaration, not merely a lack of warnings.
type StaticPlan struct {
	Plan       Plan `json:"-"`
	Matched    int  `json:"matched"`
	Missing    int  `json:"missing"`
	WrongOwner int  `json:"wrong_owner"`
	Complete   bool `json:"complete"`
}

// PreviewStatic compares identities without inferring creation or relocation.
// An absent source-free app yields an upstream warning, not an app.create.
// A proposed app.move in the ordinary plan is drift, not approval to move it.
func (d *Document) PreviewStatic(in StaticInventory) (StaticPlan, error) {
	if !d.StaticAppsOnly() {
		return StaticPlan{}, invalid("manifest", "expected only explicit static application declarations")
	}
	group := in.group()
	if group == nil {
		return StaticPlan{}, invalid("inventory", "expected a complete static application inventory")
	}
	plan, err := d.Preview(Inventory{Local: group})
	if err != nil {
		return StaticPlan{}, err
	}
	result := StaticPlan{Plan: plan}
	for _, want := range d.apps {
		have, found := group.Applications[want.domain]
		switch {
		case !found:
			result.Missing++
		case have.Team != want.team || have.Project != want.project || have.Environment != want.environment:
			result.WrongOwner++
		default:
			result.Matched++
		}
	}
	result.Complete = result.Matched == len(d.apps) && plan.Empty && len(plan.Warnings) == 0
	return result, nil
}

// Require canonical, bounded rows and exact parent links before projecting
// into maps. Duplicate app rows must not collapse to a last-writer match.
func (in StaticInventory) group() *Group {
	if in.Teams == nil || in.Projects == nil || in.Applications == nil ||
		len(in.Teams) > MaxEntries || len(in.Projects) > MaxEntries || len(in.Applications) > MaxEntries {
		return nil
	}
	for team, present := range in.Teams {
		if !present || !slugPattern.MatchString(team) {
			return nil
		}
	}
	owners := make(map[[3]string]bool)
	for key, environments := range in.Projects {
		team, project, ok := strings.Cut(key, "/")
		if !ok || !in.Teams[team] || !slugPattern.MatchString(project) || len(environments) > MaxEntries-len(owners) {
			return nil
		}
		for _, env := range environments {
			owner := [3]string{team, project, env}
			if !slugPattern.MatchString(env) || owners[owner] {
				return nil
			}
			owners[owner] = true
		}
		if !owners[[3]string{team, project, "production"}] {
			return nil
		}
	}
	apps := make(map[string]App, len(in.Applications))
	for _, row := range in.Applications {
		if !owners[[3]string{row.Team, row.Project, row.Environment}] ||
			len(row.Domain) > 253 || !strings.HasSuffix(row.Domain, ".test") {
			return nil
		}
		for _, label := range strings.Split(row.Domain, ".") {
			if !hostPattern.MatchString(label) {
				return nil
			}
		}
		if _, duplicate := apps[row.Domain]; duplicate {
			return nil
		}
		apps[row.Domain] = App{Type: "static", Team: row.Team, Project: row.Project, Environment: row.Environment}
	}
	return &Group{Teams: in.Teams, Projects: in.Projects, Applications: apps}
}
