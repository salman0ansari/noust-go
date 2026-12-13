// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import "strings"

// ProjectsOnly is narrower than a generally valid v1 document. For a
// synthetic owner comparison, no ignored fields or implicit selectors can
// be interpreted as successful comparison of outside resources.
func (d *Document) ProjectsOnly() bool { return d != nil && d.valid && d.projectsOnly }

// Check field presence before discarding the input. In particular a null
// applications section or an ignored project name cannot become an empty
// successful comparison. Raw fields are never retained by the document.
func projectDeclarations(raw any, projects []project) bool {
	obj, ok := raw.(map[string]any)
	if !ok || len(obj) != 2 || len(projects) == 0 || len(projects) > MaxEntries {
		return false
	}
	records, ok := obj["projects"].([]any)
	if !ok || len(records) != len(projects) {
		return false
	}

	seen := map[[2]string]bool{}
	remaining := MaxEntries
	for i, parsed := range projects {
		row, ok := records[i].(map[string]any)
		if !ok || !exactSlug(row["team"], parsed.team) || !exactSlug(row["project"], parsed.slug) {
			return false
		}
		key := [2]string{parsed.team, parsed.slug}
		if seen[key] {
			return false
		}
		seen[key] = true
		value, present := row["environments"]
		if !present {
			if len(row) != 2 {
				return false
			}
			continue
		}
		list, ok := value.([]any)
		// The ordinary v1 parser de-duplicates environment requests.
		// Here the explicit list itself must be unique after normalization.
		if !ok || len(row) != 3 || len(list) != len(parsed.environments) || len(list) > remaining {
			return false
		}
		remaining -= len(list)
		for j, slug := range parsed.environments {
			if !exactSlug(list[j], slug) {
				return false
			}
		}
	}
	return true
}

// Match the explicit ASCII selector boundary used by demo creation before
// case conversion (for example, do not fold a Kelvin sign into a "k").
func exactSlug(raw any, parsed string) bool {
	s, ok := raw.(string)
	if !ok || parsed == "" {
		return false
	}
	s = strings.Trim(s, " ")
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return strings.ToLower(s) == parsed
}
