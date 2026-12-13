// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
)

// AppRuns is the recorded run form, never a process or image availability
// check. Image is deliberately null: a registry reference may be private,
// and the viewer cannot establish the image currently serving a release.
type AppRuns struct {
	Domain string  `json:"domain"`
	Form   string  `json:"form"`
	Via    *string `json:"via"`
	Image  *string `json:"image"`
}

// The store already requires ordinary inventory tables. Reject generated
// fields, missing columns and composite keys before using serviceOwner's
// exact app -> project -> team and environment -> same project checks.
// A server app does not need a services row or any container table.
const runsOwnerColumns = `WITH cols AS (
    SELECT 'apps' AS src,name,type,hidden,pk FROM pragma_table_xinfo('apps','main')
    UNION ALL SELECT 'projects',name,type,hidden,pk FROM pragma_table_xinfo('projects','main')
    UNION ALL SELECT 'environments',name,type,hidden,pk FROM pragma_table_xinfo('environments','main')
    UNION ALL SELECT 'teams',name,type,hidden,pk FROM pragma_table_xinfo('teams','main')
)
SELECT count(*) FILTER (WHERE pk>0)=4 AND count(*) FILTER (WHERE hidden=0 AND (
    (name='id' AND type='INTEGER' AND pk=1)
    OR (src='apps' AND name IN ('domain','app_type') AND type='TEXT')
    OR (src='apps' AND name IN ('project_id','environment_id') AND type='INTEGER')
    OR (src='projects' AND name='team_id' AND type='INTEGER')
    OR (src='environments' AND name='project_id' AND type='INTEGER')
))=10 FROM cols`

const runsContainerColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
    (name='app_id' AND type='INTEGER' AND pk=1) OR (name='method' AND type='TEXT')
))=2 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`

// GetAppRuns follows how_it_runs.runs_of for registered 4.3 app types,
// rejecting unrecognized or inconsistent records instead of guessing.
// The immutable viewer is for an operator authorized for the full copy;
// existence of an owner chain is not a grant of team permissions.
func (s *Store) GetAppRuns(ctx context.Context, raw string) (AppRuns, error) {
	domain, err := NormalizeDomainOwner(raw)
	if err != nil {
		return AppRuns{}, err
	}
	var valid bool
	if err := s.db.QueryRowContext(ctx, runsOwnerColumns).Scan(&valid); err != nil {
		return AppRuns{}, readError(ctx, err)
	}
	if !valid {
		return AppRuns{}, ErrSchema
	}
	var count int
	var id int64
	if err := s.db.QueryRowContext(ctx, serviceOwner, domain).Scan(&count, &id); err != nil {
		return AppRuns{}, readError(ctx, err)
	}
	if count == 0 {
		return AppRuns{}, ErrNotFound
	}
	if count != 1 || id <= 0 {
		return AppRuns{}, ErrRead
	}
	const kindQuery = `SELECT CASE WHEN typeof(app_type)='text' AND octet_length(app_type) BETWEEN 1 AND 32
        THEN app_type END FROM main.apps WHERE id=?`
	var kind string
	if err := s.db.QueryRowContext(ctx, kindQuery, id).Scan(&kind); err != nil {
		return AppRuns{}, readError(ctx, err)
	}
	switch kind {
	case "adopted", "unknown":
		return AppRuns{}, ErrInvalidFilter
	case "angular", "astro", "deno", "dotnet", "elixir", "go", "java", "monorepo", "nextjs",
		"nodejs", "nuxt", "php-fpm", "python", "remix", "ruby", "rust", "static", "sveltekit", "vite":
		return AppRuns{Domain: domain, Form: "server"}, nil
	case "docker-compose":
		via := "compose"
		return AppRuns{Domain: domain, Form: "container", Via: &via}, nil
	case "container":
		if err := s.triggerColumns(ctx, "app_container", runsContainerColumns); err != nil {
			return AppRuns{}, err
		}
		const methodQuery = `SELECT CASE WHEN typeof(method)='text' AND octet_length(method)<=10
            AND method COLLATE BINARY IN ('dockerfile','railpack','image') THEN method END
            FROM main.app_container WHERE app_id=?`
		var via string
		err := s.db.QueryRowContext(ctx, methodQuery, id).Scan(&via)
		if ctx.Err() != nil {
			return AppRuns{}, ctx.Err()
		}
		if errors.Is(err, sql.ErrNoRows) {
			// As in describe_runs, older containers may predate their
			// settings row. A missing table or malformed method is NOT this case.
			via = "dockerfile"
		} else if err != nil {
			return AppRuns{}, readError(ctx, err)
		}
		return AppRuns{Domain: domain, Form: "container", Via: &via}, nil
	default:
		return AppRuns{}, ErrRead
	}
}
