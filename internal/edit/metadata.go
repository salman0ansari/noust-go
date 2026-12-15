// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/salman0ansari/noust-go/internal/appshape"
	"github.com/salman0ansari/noust-go/internal/projectshape"
	"github.com/salman0ansari/noust-go/internal/state"
)

var (
	errArguments = errors.New("invalid metadata edit arguments")
	errMissing   = errors.New("metadata target not found")
	errMetadata  = errors.New("could not apply metadata change")
	ownerSlug    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
)

const maxAppTags = 16

// Only parseChange constructs changes. Selectors are normalized before any
// database operation; no argument is interpolated into a statement.
type change struct {
	app              appshape.Creation
	op, target, name string
	team, project    string
	tags             []string
	create           projectshape.Creation
	scoped           bool
}

func parseChange(args []string) (change, error) {
	if len(args) > 1 && args[1] == "create" {
		if args[0] == "app" {
			app, err := appshape.Parse(args)
			if err != nil {
				return change{}, errArguments
			}
			return change{op: "app-create", app: app}, nil
		}
		spec, err := projectshape.Parse(args)
		if err != nil {
			return change{}, errArguments
		}
		return change{op: "create", create: spec}, nil
	}
	if len(args) < 4 {
		return change{}, errArguments
	}
	for _, arg := range args {
		if !utf8.ValidString(arg) || strings.IndexFunc(arg, func(r rune) bool { return !unicode.IsGraphic(r) }) >= 0 {
			return change{}, errArguments
		}
	}
	if args[0] == "app" && args[1] == "tag" {
		switch args[2] {
		case "add", "remove":
			if len(args) == 4 {
				return change{}, errArguments
			}
		case "set": // No tags clears the set.
		default:
			return change{}, errArguments
		}
		domain, err := state.NormalizeDomain(identifier(args[3]))
		if err != nil {
			return change{}, errArguments
		}
		c := change{op: args[2], target: domain}
		for _, raw := range args[4:] {
			tag, err := state.NormalizeTag(identifier(raw))
			if err != nil {
				return change{}, errArguments
			}
			if !slices.Contains(c.tags, tag) {
				c.tags = append(c.tags, tag)
				if len(c.tags) > maxAppTags {
					return change{}, errArguments
				}
			}
		}
		return c, nil
	}
	if args[1] != "rename" || len(args)%2 != 0 {
		return change{}, errArguments
	}
	switch args[0] {
	case "team", "project", "environment":
	default:
		return change{}, errArguments
	}
	c := change{op: args[0], target: normalizeSlug(args[2]), name: strings.TrimSpace(args[3])}
	// Unlike Python's old-name fallback, a blank new name is an argument
	// error. Do not publish an edited copy on an accidental omission.
	if c.target == "" || c.name == "" || strings.HasPrefix(c.name, "-") || utf8.RuneCountInString(c.name) > 80 {
		return change{}, errArguments
	}
	for i := 4; i < len(args); i += 2 {
		value := normalizeSlug(args[i+1])
		if value == "" {
			return change{}, errArguments
		}
		switch {
		case args[i] == "--team" && c.op != "team" && c.team == "":
			c.team = value
		case args[i] == "--project" && c.op == "environment" && c.project == "":
			c.project = value
		default:
			return change{}, errArguments
		}
	}
	// Demos require a complete owner path. Imported renames still use
	// the earlier explicit-or-default selector semantics.
	c.scoped = c.team != "" && (c.op == "project" || c.op == "environment" && c.project != "")
	if c.team == "" {
		c.team = "default"
	}
	if c.project == "" {
		c.project = "default"
	}
	return c, nil
}

// Keep selectors in Noust's ASCII vocabulary before case folding. Unicode
// display names are fine, but must not be mistaken for machine identifiers.
func identifier(value string) string {
	value = strings.TrimSpace(value)
	for _, r := range value {
		if r > unicode.MaxASCII {
			return ""
		}
	}
	return value
}

func normalizeSlug(value string) string {
	slug := strings.ToLower(identifier(value))
	if !ownerSlug.MatchString(slug) {
		return ""
	}
	return slug
}

// apply only edits a candidate transaction opened and validated by the
// workspace layer. The caller must roll back on any error. It owns commit
// and publication; nothing here emits a production audit event.
func (c change) apply(ctx context.Context, tx *sql.Tx) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tx == nil {
		return nil, errMetadata
	}
	var result any
	var err error
	switch c.op {
	case "add", "remove", "set":
		result, err = c.applyTags(ctx, tx)
	case "team", "project", "environment":
		result, err = c.rename(ctx, tx)
	default:
		return nil, errArguments
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Never return a driver's message, which can include cell values.
	if err != nil {
		switch err {
		case errArguments, errMissing:
			return nil, err
		default:
			return nil, errMetadata
		}
	}
	return result, nil
}

// Fail closed on an ambiguous selector even in an incomplete snapshot.
func uniqueTarget(ctx context.Context, tx *sql.Tx, query string, args []any, dest ...any) error {
	rows, err := tx.QueryContext(ctx, query+" LIMIT 2", args...)
	if err != nil {
		return errMetadata
	}
	defer rows.Close()
	if !rows.Next() {
		if rows.Err() != nil {
			return errMetadata
		}
		return errMissing
	}
	if rows.Scan(dest...) != nil || rows.Next() || rows.Err() != nil {
		return errMetadata
	}
	return nil
}

func storedTags(ctx context.Context, tx *sql.Tx, appID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT tag FROM app_tags WHERE app_id=? ORDER BY tag LIMIT ?", appID, maxAppTags+1)
	if err != nil {
		return nil, errMetadata
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var tag string
		if rows.Scan(&tag) != nil || len(tags) >= maxAppTags {
			return nil, errMetadata
		}
		if normalized, err := state.NormalizeTag(tag); err != nil || tag != normalized || slices.Contains(tags, tag) {
			return nil, errMetadata
		}
		tags = append(tags, tag)
	}
	if rows.Err() != nil {
		return nil, errMetadata
	}
	return tags, nil
}

func (c change) applyTags(ctx context.Context, tx *sql.Tx) (any, error) {
	var id int64
	if err := uniqueTarget(ctx, tx, "SELECT id FROM apps WHERE domain=?", []any{c.target}, &id); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, errMetadata
	}
	tags := []string{}
	if c.op != "set" {
		current, err := storedTags(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		for _, tag := range current {
			if c.op != "remove" || !slices.Contains(c.tags, tag) {
				tags = append(tags, tag)
			}
		}
	}
	if c.op != "remove" {
		for _, tag := range c.tags {
			if !slices.Contains(tags, tag) {
				tags = append(tags, tag)
			}
		}
	}
	if len(tags) > maxAppTags {
		return nil, errArguments
	}

	// AppTags.add and .remove both delegate to .set: replace even retained
	// tags, using one UTC timestamp in Python's seconds + offset format.
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05-07:00")
	if _, err := tx.ExecContext(ctx, "DELETE FROM app_tags WHERE app_id=?", id); err != nil {
		return nil, errMetadata
	}
	for _, tag := range tags {
		const insert = "INSERT INTO app_tags (app_id,tag,created_at) VALUES (?,?,?)"
		result, err := tx.ExecContext(ctx, insert, id, tag, stamp)
		if err != nil {
			return nil, errMetadata
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return nil, errMetadata
		}
	}
	slices.Sort(tags)
	return map[string]any{"domain": c.target, "tags": tags}, nil
}

func (c change) rename(ctx context.Context, tx *sql.Tx) (any, error) {
	var query, update, label, path string
	var args []any
	switch c.op {
	case "team":
		query = "SELECT id,created_at,0 FROM teams WHERE slug=?"
		update = "UPDATE teams SET name=? WHERE id=?"
		args, label, path = []any{c.target}, "Team", c.target
	case "project":
		query = `SELECT p.id,p.created_at,p.team_id FROM projects AS p
			JOIN teams AS t ON t.id=p.team_id WHERE t.slug=? AND p.slug=?`
		update = "UPDATE projects SET name=? WHERE id=?"
		args, label, path = []any{c.team, c.target}, "Project", c.team+"/"+c.target
	case "environment":
		query = `SELECT e.id,e.created_at,e.project_id FROM environments AS e
			JOIN projects AS p ON p.id=e.project_id JOIN teams AS t ON t.id=p.team_id
			WHERE t.slug=? AND p.slug=? AND e.slug=?`
		update = "UPDATE environments SET name=? WHERE id=?"
		args, label, path = []any{c.team, c.project, c.target}, "Environment", c.team+"/"+c.project+"/"+c.target
	default:
		return nil, errArguments
	}
	var id, ownerID int64
	var created float64
	if err := uniqueTarget(ctx, tx, query, args, &id, &created, &ownerID); err != nil {
		return nil, err
	}
	if id <= 0 || (c.op != "team" && ownerID <= 0) || math.IsInf(created, 0) || math.IsNaN(created) {
		return nil, errMetadata
	}
	result, err := tx.ExecContext(ctx, update, c.name, id)
	if err != nil {
		return nil, errMetadata
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return nil, errMetadata
	}
	// Preserve the public CLI projection except for the creator identity.
	row := map[string]any{"id": id, "slug": c.target, "name": c.name, "created_at": created}
	switch c.op {
	case "project":
		row["team"], row["team_id"] = c.team, ownerID
	case "environment":
		row["team"], row["project"], row["project_id"] = c.team, c.project, ownerID
	}
	return map[string]any{
		c.op: row, "message": fmt.Sprintf("%s renamed: %s is now %s", label, path, c.name),
	}, nil
}
