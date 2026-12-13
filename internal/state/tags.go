// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"encoding/json"
	"sort"
	"unicode/utf8"
)

type TagGroup struct {
	Tag          string   `json:"tag"`
	Applications []string `json:"applications"`
}

// Use the same ordered projection as the full inventory, including [] for
// an untagged app. Read only app domains and their tags, not service details,
// unrelated port/probe fields or deployment history. An orphan tag is never
// visible, and a malformed tag aggregate still fails the read.
const tagsQuery = `SELECT a.domain, (SELECT json_group_array(tag) FROM (
    SELECT tag FROM app_tags WHERE app_id=a.id ORDER BY tag
)) FROM apps AS a`

// ListTagGroups groups the whole operator-visible inventory. The binary
// order matches sort.Strings; a domain is appended once per tag occurrence.
func (s *Store) ListTagGroups(ctx context.Context) ([]TagGroup, error) {
	// Scan domains in binary index order. The outer join retains validation
	// of untagged domains; orphan tags cannot appear. A null tag maps to
	// an empty Go string as in the JSON projection, but a blob is invalid.
	const query = `SELECT a.domain,t.app_id IS NOT NULL,
        CASE WHEN typeof(t.tag) IN ('text','null') THEN coalesce(t.tag,'') END
        FROM apps AS a LEFT JOIN app_tags AS t ON t.app_id=a.id
        ORDER BY a.domain COLLATE BINARY`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	groups := make(map[string][]string)
	var domain, tag string
	var hasTag bool
	for rows.Next() {
		if err := rows.Scan(&domain, &hasTag, &tag); err != nil {
			return nil, readError(ctx, err)
		}
		if !hasTag {
			continue
		}
		if !utf8.ValidString(tag) {
			// encoding/json replaces invalid UTF-8 with replacement runes.
			tag = string([]rune(tag))
		}
		groups[tag] = append(groups[tag], domain)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return nil, err
	}
	result := make([]TagGroup, 0, len(groups))
	for tag, apps := range groups {
		result = append(result, TagGroup{Tag: tag, Applications: apps})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Tag < result[j].Tag })
	return result, nil
}

// GetAppTags returns the stored domain, not the raw requested spelling.
func (s *Store) GetAppTags(ctx context.Context, domain string) (string, []string, error) {
	key, err := NormalizeDomain(domain)
	if err != nil {
		return "", nil, err
	}
	var name string
	var raw []byte
	err = s.db.QueryRowContext(ctx, tagsQuery+" WHERE a.domain=?", key).Scan(&name, &raw)
	if err := readError(ctx, err); err != nil {
		return "", nil, err
	}
	var tags []string
	if err := json.Unmarshal(raw, &tags); err != nil {
		return "", nil, readError(ctx, err)
	}
	return name, tags, nil
}
