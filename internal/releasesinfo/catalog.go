// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasesinfo reads only the upstream Noust notes shipped in the
// binary. It neither checks for updates nor executes any text in the notes.
package releasesinfo

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode"

	noustgo "github.com/salman0ansari/noust-go"
)

// This field in the upstream ChangelogOut describes the Python package
// whose notes are being displayed. It is NOT the viewer version.
const upstreamVersion = "4.3.0"

type item struct {
	Text           string `json:"text"`
	ActionRequired bool   `json:"action_required"`
}

type entry struct {
	Version        string `json:"version"`
	Date           string `json:"date"`
	ActionRequired bool   `json:"action_required"`
	Items          []item `json:"items"`
	key            version
}

type changelog struct {
	CurrentVersion string  `json:"current_version"`
	Entries        []entry `json:"entries"`
}

type notes struct {
	Version   string `json:"version"`
	Available bool   `json:"available"`
	Entry     *entry `json:"entry"`
	URL       string `json:"url"`
	Reason    string `json:"reason"`
}

// Compare decimal components by length and value, avoiding both integer
// overflow and lexical comparisons such as 3.1.9 > 3.1.10.
type version [3]string

func parseVersion(raw string) (version, bool) {
	var v version
	for i := range v {
		part, tail, more := strings.Cut(raw, ".")
		if part == "" || more != (i < 2) {
			return version{}, false
		}
		// Python's dotted-number pattern accepts Unicode decimal digits.
		// Each consecutive decimal block consists of one or more sets of ten.
		for _, r := range part {
			if !unicode.IsDigit(r) {
				return version{}, false
			}
		}
		part = strings.Map(func(r rune) rune {
			if r <= '9' {
				return r
			}
			start := r
			for unicode.IsDigit(start - 1) {
				start--
			}
			return '0' + (r-start)%10
		}, part)
		v[i] = strings.TrimLeft(part, "0")
		raw = tail
	}
	return v, true
}

func compare(a, b version) int {
	for i := range a {
		if c := cmp.Compare(len(a[i]), len(b[i])); c != 0 {
			return c
		}
		if c := strings.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

type catalog []entry

var packaged = sync.OnceValues(func() (catalog, error) { return decode(noustgo.Changelog()) })

func decode(data []byte) (catalog, error) {
	var doc struct {
		Entries catalog `json:"entries"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Entries == nil {
		return catalog{}, nil
	}
	for i := range doc.Entries {
		e := &doc.Entries[i]
		key, ok := parseVersion(e.Version)
		if !ok {
			return nil, errors.New("invalid packaged version")
		}
		e.key = key
		// As in core/changelog.py: discard empty lines and derive the
		// release-level flag from the remaining items, not from stored metadata.
		e.ActionRequired = false
		lines := make([]item, 0, len(e.Items))
		for _, line := range e.Items {
			if line.Text != "" {
				lines = append(lines, line)
				e.ActionRequired = e.ActionRequired || line.ActionRequired
			}
		}
		e.Items = lines
	}
	slices.SortStableFunc(doc.Entries, func(a, b entry) int { return compare(b.key, a.key) })
	return doc.Entries, nil
}

func (c catalog) list(since *version, limit int) changelog {
	end := min(len(c), limit)
	if since != nil {
		for i := range c[:end] {
			if compare(c[i].key, *since) <= 0 {
				end = i
				break
			}
		}
	}
	return changelog{CurrentVersion: upstreamVersion, Entries: c[:end]}
}

func (c catalog) release(requested string) notes {
	// Only an exact upstream tag can identify a bundled release. No
	// link or fallback remote lookup is generated for a missing version.
	for i := range c {
		if c[i].Version == requested && len(c[i].Items) != 0 {
			return notes{Version: requested, Available: true, Entry: &c[i]}
		}
	}
	return notes{Version: requested, Reason: "No bundled upstream Noust notes for this version. Online lookup is unavailable offline."}
}
