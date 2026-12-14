// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

const (
	ownerIDLimit     = 1_000_000
	ownerTimeMin     = 1740000000
	ownerTimeMax     = 1740003600
	ownerStampLayout = "2006-01-02 15:04:05"
)

type ownerRow struct {
	id, parent int64
	slug, name string
	created    float64
}

type ownerGraph struct {
	teams, projects, envs []ownerRow
	sequence              [3]int64
	stamps                [2]string
}

func (g ownerGraph) equal(h ownerGraph) bool {
	return slices.Equal(g.teams, h.teams) && slices.Equal(g.projects, h.projects) &&
		slices.Equal(g.envs, h.envs) && g.sequence == h.sequence && g.stamps == h.stamps
}

func ownerWord(s string, space, lower bool) bool {
	letter := func(b byte) bool {
		return b >= 'a' && b <= 'z' || !lower && b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
	}
	if s == "" || !letter(s[0]) || !letter(s[len(s)-1]) {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !letter(b) && b != '-' && (!space || b != ' ') {
			return false
		}
	}
	return true
}

func ownerSlug(s string) bool {
	word, ok := strings.CutPrefix(s, "fixture-")
	return ok && len(word) <= 32 && ownerWord(word, false, true)
}

func ownerDisplay(s string) bool {
	word, ok := strings.CutPrefix(s, "Fixture ")
	return ok && len(s) <= 64 && ownerWord(word, true, false)
}

const ownerFields = `
	CASE WHEN typeof(slug)='text' AND length(CAST(slug AS BLOB))<=40 THEN slug END,
	CASE WHEN typeof(name)='text' AND length(CAST(name AS BLOB))<=64 THEN name END,
	CASE WHEN typeof(created_at)='real' THEN created_at END,
	created_by IS NULL`

const (
	teamRead    = "SELECT id,0," + ownerFields + " FROM main.teams ORDER BY id LIMIT 5"
	projectRead = "SELECT id,CASE WHEN typeof(team_id)='integer' THEN team_id END," + ownerFields +
		" FROM main.projects ORDER BY id LIMIT 13"
	envRead = "SELECT id,CASE WHEN typeof(project_id)='integer' THEN project_id END," + ownerFields +
		" FROM main.environments ORDER BY id LIMIT 25"
)

func readOwners(ctx context.Context, db *sql.Conn, query string, max int, env bool) ([]ownerRow, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, ErrSchema
	}
	defer rows.Close()
	var prior int64
	out := make([]ownerRow, 0, max)
	for rows.Next() {
		var v ownerRow
		var noCreator bool
		if len(out) == max || rows.Scan(&v.id, &v.parent, &v.slug, &v.name, &v.created, &noCreator) != nil ||
			v.id <= prior || v.id > ownerIDLimit || !noCreator ||
			!(v.created >= ownerTimeMin && v.created < ownerTimeMax) {
			return nil, ErrSchema
		}
		if env && v.slug == "production" {
			if v.name != "Production" {
				return nil, ErrSchema
			}
		} else if !ownerSlug(v.slug) || !ownerDisplay(v.name) {
			return nil, ErrSchema
		}
		prior = v.id
		out = append(out, v)
	}
	if len(out) == 0 || rows.Err() != nil || rows.Close() != nil {
		return nil, ErrSchema
	}
	return out, nil
}

// Only names from the verified rebuilt catalogue arrive here. Never
// retrieve a value from an unrelated table, even to report the refusal.
func noUnrelatedOwnerRows(ctx context.Context, db *sql.Conn, trustedTables []string) error {
	for _, table := range trustedTables {
		switch table {
		case "teams", "projects", "environments", "sqlite_sequence", "schema_version":
			continue
		}
		if table == "" {
			return ErrSchema
		}
		for i := range len(table) {
			b := table[i]
			if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_') {
				return ErrSchema
			}
		}
		var anyRow bool
		if db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main."`+table+`" LIMIT 1)`).Scan(&anyRow) != nil || anyRow {
			return ErrSchema
		}
	}
	return nil
}

func readOwnerGraph(ctx context.Context, db *sql.Conn, version int, trustedTables []string,
	policy *ownerReadPolicy) (ownerGraph, error) {
	var g ownerGraph
	if err := noUnrelatedOwnerRows(ctx, db, trustedTables); err != nil {
		return ownerGraph{}, err
	}
	if err := ownerIntegrity(ctx, db, policy); err != nil {
		return ownerGraph{}, err
	}
	var err error
	if g.teams, err = readOwners(ctx, db, teamRead, 4, false); err != nil {
		return ownerGraph{}, err
	}
	if g.projects, err = readOwners(ctx, db, projectRead, 12, false); err != nil {
		return ownerGraph{}, err
	}
	if g.envs, err = readOwners(ctx, db, envRead, 24, true); err != nil {
		return ownerGraph{}, err
	}
	if !g.relations() || g.readSequence(ctx, db) != nil || g.readStamps(ctx, db, version, policy) != nil {
		return ownerGraph{}, ErrSchema
	}
	return g, nil
}

func (g ownerGraph) relations() bool {
	teamProjects := make(map[int64]int)
	production := make(map[int64]int)
	for _, team := range g.teams {
		teamProjects[team.id] = 0
	}
	for _, project := range g.projects {
		if _, exists := teamProjects[project.parent]; !exists {
			return false
		}
		teamProjects[project.parent]++
		production[project.id] = 0
	}
	for _, n := range teamProjects {
		if n == 0 {
			return false
		}
	}
	for _, env := range g.envs {
		if _, exists := production[env.parent]; !exists {
			return false
		}
		if env.slug == "production" {
			production[env.parent]++
		}
	}
	for _, n := range production {
		if n != 1 {
			return false
		}
	}
	return true
}

var ownerSequenceNames = [...]string{"teams", "projects", "environments"}

func (g *ownerGraph) readSequence(ctx context.Context, db *sql.Conn) error {
	const query = `SELECT CASE WHEN typeof(name)='text' AND length(CAST(name AS BLOB))<=12 THEN name END,
		CASE WHEN typeof(seq)='integer' THEN seq END FROM main.sqlite_sequence ORDER BY name LIMIT 4`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return ErrSchema
	}
	defer rows.Close()
	var seen [3]bool
	maxID := [3]int64{g.teams[len(g.teams)-1].id, g.projects[len(g.projects)-1].id, g.envs[len(g.envs)-1].id}
	seenCount := 0
	for rows.Next() {
		var name string
		var seq int64
		if rows.Scan(&name, &seq) != nil {
			return ErrSchema
		}
		pos := slices.Index(ownerSequenceNames[:], name)
		if pos < 0 || seen[pos] || seq < maxID[pos] || seq > ownerIDLimit {
			return ErrSchema
		}
		seen[pos], g.sequence[pos] = true, seq
		seenCount++
	}
	if seenCount != len(ownerSequenceNames) || rows.Err() != nil || rows.Close() != nil {
		return ErrSchema
	}
	return nil
}

func (g *ownerGraph) readStamps(ctx context.Context, db *sql.Conn, end int, policy *ownerReadPolicy) error {
	defer policy.withCanonicalDefaults()()
	const query = `SELECT version,CASE WHEN typeof(applied_at)='text' AND
		length(CAST(applied_at AS BLOB))=19 THEN applied_at END
		FROM main.schema_version ORDER BY version LIMIT 4`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return ErrSchema
	}
	defer rows.Close()
	next := 16
	for rows.Next() {
		var version int
		var stamp string
		if rows.Scan(&version, &stamp) != nil || version != next || version > end {
			return ErrSchema
		}
		timestamp, err := time.ParseInLocation(ownerStampLayout, stamp, time.UTC)
		if err != nil || timestamp.Format(ownerStampLayout) != stamp {
			return ErrSchema
		}
		if version <= 17 {
			g.stamps[version-16] = stamp
		}
		next++
	}
	if next != end+1 || rows.Err() != nil || rows.Close() != nil {
		return ErrSchema
	}
	return nil
}

func seedOwnerGraph(ctx context.Context, db *sql.Conn, g ownerGraph) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrMigration
	}
	defer tx.Rollback()
	for _, row := range g.teams {
		if _, err := tx.ExecContext(ctx, `INSERT INTO main.teams(id,slug,name,created_at,created_by)
			VALUES(?,?,?,?,NULL)`, row.id, row.slug, row.name, row.created); err != nil {
			return ErrMigration
		}
	}
	for _, row := range g.projects {
		if _, err := tx.ExecContext(ctx, `INSERT INTO main.projects(id,team_id,slug,name,created_at,created_by)
			VALUES(?,?,?,?,?,NULL)`, row.id, row.parent, row.slug, row.name, row.created); err != nil {
			return ErrMigration
		}
	}
	for _, row := range g.envs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO main.environments(id,project_id,slug,name,created_at,created_by)
			VALUES(?,?,?,?,?,NULL)`, row.id, row.parent, row.slug, row.name, row.created); err != nil {
			return ErrMigration
		}
	}
	changedOne := func(query string, values ...any) bool {
		result, err := tx.ExecContext(ctx, query, values...)
		if err != nil {
			return false
		}
		n, err := result.RowsAffected()
		return err == nil && n == 1
	}
	for i, name := range ownerSequenceNames {
		if !changedOne("UPDATE main.sqlite_sequence SET seq=? WHERE name=?", g.sequence[i], name) {
			return ErrMigration
		}
	}
	for i, stamp := range g.stamps {
		if !changedOne("UPDATE main.schema_version SET applied_at=? WHERE version=?", stamp, 16+i) {
			return ErrMigration
		}
	}
	if ctx.Err() != nil || tx.Commit() != nil {
		return ErrMigration
	}
	return nil
}
