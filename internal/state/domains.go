// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"strings"
)

// The upstream listing has no pagination. Refuse an oversized inventory
// rather than silently omitting a name or claiming the result is complete.
const maxAppDomains = 2048

// DomainRecord contains configuration, never a live routing or TLS verdict.
type DomainRecord struct {
	Domain  string `json:"domain"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"`
}

type DomainInventory struct {
	Snapshot           bool           `json:"snapshot"`
	App                string         `json:"app"`
	SynthesizedPrimary bool           `json:"synthesized_primary"`
	Items              []DomainRecord `json:"items"`
}

// NormalizeDomainOwner accepts a bare application name, not a wildcard,
// URL or numeric address. Only fold ASCII case in the caller's spelling;
// stored names must already be canonical.
func NormalizeDomainOwner(input string) (string, error) {
	name := strings.Trim(input, " ")
	if len(name) > 253 || strings.Trim(name, "0123456789.") == "" {
		return "", ErrInvalidFilter
	}
	for i := range name {
		if name[i] < '!' || name[i] > '~' {
			return "", ErrInvalidFilter
		}
	}
	return NormalizeDomain(name)
}

// Only stored columns are eligible. A view or generated column could
// otherwise project settings or private text under a familiar name.
const domainColumns = `SELECT
    (SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='id' AND type='INTEGER' AND pk=1) OR (name='domain' AND type='TEXT')
    ))=2 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo('apps','main'))
    AND (SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='id' AND type='INTEGER' AND pk=1) OR
        (name IN ('app_id','enabled') AND type='INTEGER') OR
        (name IN ('domain','kind') AND type='TEXT')
    ))=5 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo('domains','main'))`

// Never read an entire app or domain row. Keep text bounded in SQLite and
// reject duplicate ownership, including a conflicting app whose own primary
// row is missing. A failed CASE produces NULL, which cannot scan as a
// non-nullable field. Both domain lookups are indexed in the v18 schema.
const domainRows = `SELECT
    CASE WHEN d.id>0 AND typeof(d.app_id)='integer'
        AND typeof(d.domain)='text' AND octet_length(d.domain) BETWEEN 1 AND 255
        AND NOT EXISTS (SELECT 1 FROM main.apps a
            WHERE a.domain COLLATE BINARY=d.domain AND a.id<>d.app_id)
        AND NOT EXISTS (SELECT 1 FROM main.domains other
            WHERE other.domain COLLATE BINARY=d.domain AND other.id<>d.id)
        THEN d.domain END,
    CASE WHEN typeof(d.kind)='text' AND octet_length(d.kind)<=8
        AND d.kind COLLATE BINARY IN ('primary','alias','redirect') THEN d.kind END,
    CASE WHEN typeof(d.enabled)='integer' AND d.enabled IN (0,1) THEN d.enabled END
FROM main.domains d WHERE d.app_id=? ORDER BY d.id LIMIT ?`

// ListDomains matches NoustStore.list_domains(include_disabled=True) for
// recorded names. Unknown applications have no names. Missing tables,
// malformed names or inconsistent ownership are not an empty inventory.
func (s *Store) ListDomains(ctx context.Context, app string) (DomainInventory, error) {
	key, err := NormalizeDomainOwner(app)
	if err != nil {
		return DomainInventory{}, err
	}
	present, err := s.optionalTable(ctx, "domains")
	if err != nil {
		return DomainInventory{}, err
	}
	if !present {
		return DomainInventory{}, ErrSchema
	}
	var valid bool
	if err := s.db.QueryRowContext(ctx, domainColumns).Scan(&valid); err != nil {
		return DomainInventory{}, readError(ctx, err)
	}
	if !valid {
		return DomainInventory{}, ErrSchema
	}
	const owner = `SELECT count(*),coalesce(min(id),0) FROM main.apps WHERE domain COLLATE BINARY=?`
	var count int
	var id int64
	if err := s.db.QueryRowContext(ctx, owner, key).Scan(&count, &id); err != nil {
		return DomainInventory{}, readError(ctx, err)
	}
	result := DomainInventory{Snapshot: true, App: key, Items: []DomainRecord{}}
	if count == 0 {
		return result, nil
	}
	if count != 1 || id <= 0 {
		return DomainInventory{}, ErrRead
	}

	// Reserve the first slot for the mandatory primary. Stable partitioning
	// by kind preserves insertion order within each group, while ORDER BY id
	// lets SQLite stop after a bounded prefix of the app_id index.
	result.SynthesizedPrimary = true
	result.Items = append(result.Items, DomainRecord{Domain: key, Kind: "primary", Enabled: true})
	rows, err := s.db.QueryContext(ctx, domainRows, id, maxAppDomains+1)
	if err != nil {
		return DomainInventory{}, readError(ctx, err)
	}
	defer rows.Close()
	var redirects []DomainRecord
	for rows.Next() {
		var d DomainRecord
		if err := rows.Scan(&d.Domain, &d.Kind, &d.Enabled); err != nil {
			return DomainInventory{}, readError(ctx, err)
		}
		if d.Kind == "primary" {
			if !result.SynthesizedPrimary || d.Domain != key || !d.Enabled {
				return DomainInventory{}, ErrRead
			}
			result.SynthesizedPrimary = false
			continue
		}
		base, wildcard := strings.CutPrefix(d.Domain, "*.")
		canonical, err := NormalizeDomainOwner(base)
		if err != nil || base != canonical || d.Domain == key || (wildcard && d.Kind != "alias") {
			return DomainInventory{}, ErrRead
		}
		if len(result.Items)+len(redirects) >= maxAppDomains {
			return DomainInventory{}, ErrRead
		}
		if d.Kind == "alias" {
			result.Items = append(result.Items, d)
		} else {
			redirects = append(redirects, d)
		}
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return DomainInventory{}, err
	}
	if result.SynthesizedPrimary {
		// Inference is only valid if no other row claims the app's name.
		const claimed = `SELECT EXISTS(SELECT 1 FROM main.domains WHERE domain COLLATE BINARY=?)`
		var conflict bool
		if err := s.db.QueryRowContext(ctx, claimed, key).Scan(&conflict); err != nil {
			return DomainInventory{}, readError(ctx, err)
		}
		if conflict {
			return DomainInventory{}, ErrRead
		}
	}
	result.Items = append(result.Items, redirects...)
	return result, nil
}
