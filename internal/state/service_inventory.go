// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"regexp"
	"strings"
)

// The store has no service pagination. Bound the entire selected inventory
// before applying filters; never return a truncated or partly validated list.
const maxRecordedServices = 2048

// ServiceFilter requires one bare application domain. Empty Status and nil
// Enabled mean all recorded values within that application, never all apps.
type ServiceFilter struct {
	Domain, Status string
	Enabled        *bool
}

// RecordedService is only the saved label and enabled flag. These fields
// do not establish unit installation, management, timer state or liveness.
type RecordedService struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"`
}

// Open already requires these five ordinary tables. Check the projection
// separately: smaller v18 inventory copies can lack service details. Reject
// generated columns and non-unique/composite id keys even on empty tables.
const serviceColumns = `WITH cols AS (
    SELECT 'apps' AS src,name,type,hidden,pk FROM pragma_table_xinfo('apps','main')
    UNION ALL SELECT 'services',name,type,hidden,pk FROM pragma_table_xinfo('services','main')
    UNION ALL SELECT 'projects',name,type,hidden,pk FROM pragma_table_xinfo('projects','main')
    UNION ALL SELECT 'environments',name,type,hidden,pk FROM pragma_table_xinfo('environments','main')
    UNION ALL SELECT 'teams',name,type,hidden,pk FROM pragma_table_xinfo('teams','main')
)
SELECT count(*) FILTER (WHERE pk>0)=5 AND count(*) FILTER (WHERE hidden=0 AND (
    (name='id' AND type='INTEGER' AND pk=1)
    OR (src='apps' AND name='domain' AND type='TEXT')
    OR (src='apps' AND name IN ('project_id','environment_id') AND type='INTEGER')
    OR (src='projects' AND name='team_id' AND type='INTEGER')
    OR (src='environments' AND name='project_id' AND type='INTEGER')
    OR (src='services' AND name IN ('app_id','enabled') AND type='INTEGER')
    OR (src='services' AND name IN ('name','status','created_at') AND type='TEXT')
))=15 FROM cols`

// Count owners *before* rejecting a missing or crossed link. An inner join
// would hide an invalid second owner, or turn broken placement into an empty
// list. A noncanonical spelling cannot shadow a canonical application.
const serviceOwner = `SELECT count(*), coalesce(max(CASE WHEN
    typeof(a.domain)='text' AND a.domain COLLATE BINARY=?1
    AND typeof(a.id)='integer' AND a.id>0
    AND typeof(a.project_id)='integer' AND p.id>0
    AND typeof(a.environment_id)='integer' AND e.id>0
    AND typeof(e.project_id)='integer' AND e.project_id=p.id
    AND typeof(p.team_id)='integer' AND t.id>0 THEN a.id END),0)
FROM main.apps a
LEFT JOIN main.projects p ON p.id=a.project_id
LEFT JOIN main.teams t ON t.id=p.team_id
LEFT JOIN main.environments e ON e.id=a.environment_id
WHERE trim(a.domain,' ') COLLATE NOCASE=?1`

// Keep every cell bounded before copying into Go and before sorting. Null
// from a failed guard cannot scan into its non-nullable destination. Only
// selected app rows are considered, except to verify unique recorded names.
// ServiceManager._stored_service_names drops one .service suffix. Two
// records for that same unit are ambiguous; do not infer which row owns it.
// A service's unit_file, command, environment, working directory, account,
// group, port and update detail never enter the projection.
const serviceRows = `WITH selected AS MATERIALIZED (
    SELECT id,
        CASE WHEN typeof(id)='integer' AND id>0 AND typeof(app_id)='integer'
            AND typeof(name)='text' AND octet_length(name) BETWEEN 1 AND 64 THEN name END AS name,
        CASE WHEN typeof(enabled)='integer' AND enabled IN (0,1) THEN enabled END AS enabled,
        CASE WHEN typeof(status)='text' AND octet_length(status)<=8
            AND status COLLATE BINARY IN ('active','inactive','failed') THEN status END AS status,
        CASE WHEN typeof(created_at)='text' AND octet_length(created_at) BETWEEN 19 AND 32
            THEN created_at END AS stamp
    FROM main.services WHERE app_id=? LIMIT ?
)
SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM main.services other
        WHERE other.id IS NOT s.id AND other.name COLLATE BINARY IN (
            s.name, CASE WHEN substr(s.name,-8)='.service' THEN substr(s.name,1,length(s.name)-8)
                ELSE s.name||'.service' END)) THEN s.name END,
    s.enabled,s.status,s.stamp
FROM selected s ORDER BY s.stamp COLLATE BINARY DESC,s.id ASC`

// validators/names.py: validate_service_name and case-insensitive DOS names.
var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)
var reservedServiceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])$`)

// ListRecordedServices reads an operator-owned, closed snapshot. Match
// NoustStore.list_services' saved values and descending creation-text order,
// with ascending id for ties. This is not ServiceManager.list_services.
// A scope check validates stored relationships, not caller authorization.
func (s *Store) ListRecordedServices(ctx context.Context, f ServiceFilter) ([]RecordedService, error) {
	key, err := NormalizeDomainOwner(f.Domain)
	if err != nil {
		return nil, err
	}
	switch f.Status {
	case "", "active", "inactive", "failed":
	default:
		return nil, ErrInvalidFilter
	}
	var valid bool
	if err := s.db.QueryRowContext(ctx, serviceColumns).Scan(&valid); err != nil {
		return nil, readError(ctx, err)
	}
	if !valid {
		return nil, ErrSchema
	}
	var count int
	var id int64
	if err := s.db.QueryRowContext(ctx, serviceOwner, key).Scan(&count, &id); err != nil {
		return nil, readError(ctx, err)
	}
	if count == 0 {
		return nil, ErrNotFound
	}
	if count != 1 || id <= 0 {
		return nil, ErrRead
	}

	rows, err := s.db.QueryContext(ctx, serviceRows, id, maxRecordedServices+1)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer rows.Close()
	result := []RecordedService{}
	n := 0
	for rows.Next() {
		n++
		if n > maxRecordedServices {
			return nil, ErrRead
		}
		var item RecordedService
		var stamp string
		if err := rows.Scan(&item.Name, &item.Enabled, &item.Status, &stamp); err != nil {
			return nil, readError(ctx, err)
		}
		// NoustStore writes local ISO timestamps. The SQL column default
		// uses a space instead of T. Do not convert timezones or re-sort.
		if !serviceName.MatchString(item.Name) || reservedServiceName.MatchString(strings.TrimSuffix(item.Name, ".service")) ||
			!validTriggerTime(strings.Replace(stamp, " ", "T", 1), true) {
			return nil, ErrRead
		}
		if (f.Status == "" || f.Status == item.Status) && (f.Enabled == nil || *f.Enabled == item.Enabled) {
			result = append(result, item)
		}
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return nil, err
	}
	return result, nil
}
