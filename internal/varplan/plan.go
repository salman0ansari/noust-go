// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package varplan

import (
	"cmp"
	"slices"
)

func (a Audience) valid() bool { return a == Both || a == Build || a == Runtime }

// read_environment starts with file names. Only a materialized build row can
// introduce a name absent from that file or override a file declaration.
func previous(f Fixture) (map[string]Stored, error) {
	prior := make(map[string]Stored, len(f.FileNames))
	for _, name := range f.FileNames {
		if !appName(name) {
			return nil, ErrInvalid
		}
		if _, exists := prior[name]; exists {
			return nil, ErrDuplicate
		}
		prior[name] = Stored{Name: name, AppID: f.Subject.AppID, Audience: Both, Source: Source{Kind: Literal}}
	}
	seen := make(map[string]bool, len(f.Stored))
	for _, r := range f.Stored {
		if r.AppID != f.Subject.AppID {
			return nil, ErrScope
		}
		if !appName(r.Name) || !r.Source.valid(false) || !r.Audience.valid() || (r.BuildPresent && r.Audience != Build) {
			return nil, ErrInvalid
		}
		if seen[r.Name] {
			return nil, ErrDuplicate
		}
		seen[r.Name] = true
		_, inFile := prior[r.Name]
		if r.Audience == Build && !r.BuildPresent || r.Audience != Build && !inFile {
			continue
		}
		prior[r.Name] = r
		if len(prior) > MaxVariables {
			return nil, ErrLimit
		}
	}
	return prior, nil
}

func requested(f Fixture) (map[string]Audience, error) {
	choices := make(map[string]Audience, len(f.Desired))
	for _, d := range f.Desired {
		if !appName(d.Name) || !d.Source.valid(true) {
			return nil, ErrInvalid
		}
		if _, exists := choices[d.Name]; exists {
			return nil, ErrDuplicate
		}
		choices[d.Name] = ""
	}
	seen := make(map[string]bool, len(f.Overrides))
	for _, r := range f.Overrides {
		if !appName(r.Name) || r.Audience != "" && !r.Audience.valid() {
			return nil, ErrAudience
		}
		if _, exists := choices[r.Name]; !exists {
			return nil, ErrAudience
		}
		if seen[r.Name] {
			return nil, ErrDuplicate
		}
		seen[r.Name] = true
		choices[r.Name] = r.Audience
	}
	return choices, nil
}

// Preview plans the complete desired set, not a patch. Explicit references
// follow only the named scope; there is no implicit shared-variable injection.
// Retain means the caller has already established an unchanged prior binding:
// it preserves the prior source without evaluating or looking it up again.
func Preview(subject Subject, f Fixture) (Plan, error) {
	if !subject.valid() || f.Subject != subject {
		return Plan{}, ErrScope
	}
	if !f.Complete || f.FileNames == nil || f.Stored == nil || f.Shared == nil || f.Desired == nil ||
		(f.Fields.PRNumber && !f.Fields.PreviewOf) {
		return Plan{}, ErrInvalid
	}
	if len(f.FileNames) > MaxVariables || len(f.Stored) > MaxVariables || len(f.Shared) > 4*MaxVariables ||
		len(f.Desired) > MaxVariables || len(f.Overrides) > MaxVariables {
		return Plan{}, ErrLimit
	}
	index, err := sharedIndex(f)
	if err != nil {
		return Plan{}, err
	}
	prior, err := previous(f)
	if err != nil {
		return Plan{}, err
	}
	choices, err := requested(f)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{MetadataOnly: true, Bindings: make([]Binding, 0, len(f.Desired)),
		Runtime: []string{}, BuildOnly: []string{}, HideFromBuild: []string{}, Rows: []string{}, Removed: []string{}}
	for _, d := range f.Desired {
		old, exists := prior[d.Name]
		audience := choices[d.Name]
		if audience == "" {
			audience = Both
			if exists {
				audience = old.Audience
			}
		}
		b := Binding{Name: d.Name, Audience: audience, Source: d.Source, Trace: []Origin{}}
		if d.Source.Kind == Retain {
			if !exists {
				return Plan{}, ErrMissing
			}
			b.Retained = true
			b.Source = old.Source
		} else {
			b.Trace, err = trace(f, index, d.Source)
			if err != nil {
				return Plan{}, err
			}
		}
		p.Bindings = append(p.Bindings, b)
	}
	slices.SortFunc(p.Bindings, func(a, b Binding) int {
		return cmp.Compare(a.Name, b.Name)
	})
	for _, b := range p.Bindings {
		if b.Audience == Build {
			if !f.Builds {
				return Plan{}, ErrNoBuild
			}
			p.BuildOnly = append(p.BuildOnly, b.Name)
		} else {
			p.Runtime = append(p.Runtime, b.Name)
			if b.Audience == Runtime {
				p.HideFromBuild = append(p.HideFromBuild, b.Name)
			}
		}
		if b.Audience != Both || b.Source.Kind == Reference {
			p.Rows = append(p.Rows, b.Name)
		}
	}
	for name := range prior {
		if _, exists := choices[name]; !exists {
			p.Removed = append(p.Removed, name)
		}
	}
	slices.Sort(p.Removed)
	return p, nil
}
