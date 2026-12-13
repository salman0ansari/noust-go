// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/salman0ansari/noust-go/internal/state"
)

type report struct {
	rows [][]string
}

func (r *report) add(cells ...string) { r.rows = append(r.rows, cells) }

// Quote controls, including terminal escapes, before they reach a human's
// terminal. All machine-readable output goes through encoding/json instead.
func (r report) write(out io.Writer) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, row := range r.rows {
		for i, s := range row {
			if strings.IndexFunc(s, func(c rune) bool { return !unicode.IsPrint(c) }) >= 0 {
				row[i] = strconv.Quote(s)
			}
		}
		if _, err := fmt.Fprintln(w, strings.Join(row, "\t")); err != nil {
			return err
		}
	}
	return w.Flush()
}

func cell[T any](value *T) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprint(*value)
}

type object = map[string]any

// Keep the CLI contract separate from the HTTP app DTO. The Python list
// resolves current health, while status reads the stored deploy-time value.
func listApps(ctx context.Context, db *state.Store, filter state.AppFilter) (any, report, error) {
	var r report
	result, err := db.ListApps(ctx, filter)
	if err != nil {
		return nil, r, err
	}
	owners := filter.Team != "" || filter.Project != "" || filter.Environment != ""
	if !owners && len(result.Apps) != 0 {
		teams, err := db.ListTeams(ctx)
		if err != nil {
			return nil, r, err
		}
		owners = len(teams) > 1
	}
	items := make([]object, 0, len(result.Apps))
	if db.StaticDemo() {
		r.add("Static application records (demo)")
	} else {
		r.add("Deployed Applications (snapshot)")
	}
	if len(result.Apps) == 0 {
		if db.StaticDemo() {
			r.add("No applications registered")
		} else {
			r.add("No applications deployed")
		}
		return object{"items": items}, r, nil
	}
	headers := []string{"Domain", "Type", "Status", "Port", "SSL"}
	if owners {
		headers = append(headers, "Project")
	}
	r.add(headers...)
	for _, a := range result.Apps {
		label, detail := "Unknown", "live state unavailable in a snapshot"
		var healthy *bool
		if db.StaticDemo() {
			label, detail = "Not deployed", "static demo metadata only; no health check or server"
		} else if a.Status == "static" {
			static := true
			label, healthy, detail = "Static", &static, "served directly by the web server"
		}
		item := object{
			"domain": a.Domain, "type": a.AppType, "port": a.Port, "ssl_enabled": a.SSLEnabled,
			"status": label, "healthy": healthy, "detail": detail,
		}
		row := []string{a.Domain, a.AppType, label, cell(a.Port), yesNo(a.SSLEnabled)}
		if owners {
			item["team"], item["project"], item["environment"] = a.Team, a.Project, a.Environment
			row = append(row, strings.Join([]string{cell(a.Team), cell(a.Project), cell(a.Environment)}, "/"))
		}
		items = append(items, item)
		r.add(row...)
	}
	r.add(fmt.Sprintf("Total: %d apps (live health not checked)", result.Total))
	return object{"items": items}, r, nil
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func listDomains(ctx context.Context, db *state.Store, app string) (any, report, error) {
	var r report
	inventory, err := db.ListDomains(ctx, app)
	if err != nil {
		return nil, r, errors.New("domain inventory is unavailable or too large in this snapshot")
	}
	if len(inventory.Items) == 0 {
		return nil, r, errors.New("Application not found in this snapshot")
	}
	r.add("Domains for " + inventory.App + " (snapshot, no live checks)")
	r.add("Domain", "Kind", "Enabled", "Source")
	for _, d := range inventory.Items {
		source := "recorded"
		if d.Kind == "primary" && inventory.SynthesizedPrimary {
			source = "inferred from app"
		}
		r.add(d.Domain, d.Kind, yesNo(d.Enabled), source)
	}
	return inventory, r, nil
}

func status(ctx context.Context, db *state.Store, domain string) (any, report, error) {
	var r report
	app, err := db.GetApp(ctx, domain)
	if errors.Is(err, state.ErrNotFound) {
		return nil, r, fmt.Errorf("Application not found: %s", domain)
	}
	if err != nil {
		return nil, r, err
	}
	site, databases, err := db.AppRelations(ctx, domain)
	if err != nil {
		return nil, r, err
	}
	r.add("Status: " + domain + " (snapshot)")
	r.add("Type", app.AppType)
	if db.StaticDemo() {
		r.add("Status", "Not deployed")
	} else {
		r.add("Status at deploy", app.StoredStatus)
	}
	r.add("Path", app.Path)
	r.add("Static", yesNo(app.IsStatic))
	r.add("Port", cell(app.Port))
	r.add("Source", cell(app.Source))
	r.add("Branch", cell(app.Branch))
	r.add("Deployed", cell(app.DeployedAt))
	if site != nil {
		r.add("Web Server", site.Webserver)
		r.add("SSL", yesNo(site.SSLEnabled))
		r.add("Config", site.ConfigPath)
	}
	var service object
	if app.Unit != nil {
		service = object{"name": app.Unit, "active": nil, "enabled": nil, "pid": nil, "uptime": nil}
		r.add("Service", *app.Unit+" (live state unknown)")
	}
	for _, d := range databases {
		r.add("Database ("+d.Engine+")", d.Name)
	}
	return object{"app": object{
		"domain": app.Domain, "type": app.AppType, "status": app.StoredStatus,
		"path": app.Path, "is_static": app.IsStatic, "port": app.Port,
		"source": app.Source, "branch": app.Branch, "deployed_at": app.DeployedAt,
		"site": site, "service": service, "databases": databases,
	}}, r, nil
}

// History is a Go-only paged deployment view, not 'releases list'. It also
// works for applications that are no longer deployed.
func history(ctx context.Context, db *state.Store, filter state.DeploymentFilter) (any, report, error) {
	var r report
	page, err := db.ListDeployments(ctx, filter)
	if err != nil {
		return nil, r, err
	}
	r.add("ID", "Domain", "Status", "Trigger", "Started", "Commit")
	for _, d := range page.Items {
		label := d.Status
		if d.Cancelled {
			label = "cancelled"
		}
		r.add(strconv.FormatInt(d.ID, 10), d.Domain, label, d.TriggeredBy, cell(d.StartedAt), cell(d.GitCommit))
	}
	r.add(fmt.Sprintf("Showing %d of %d deployments (snapshot)", len(page.Items), page.Total))
	if page.NextBeforeID != nil {
		r.add("Next page: --before-id " + cell(page.NextBeforeID))
	}
	return page, r, nil
}

// Report the stored offset, not the timezone of the workstation reading
// the copy. Even an empty ledger is different from an unreadable one.
func cronHistory(ctx context.Context, db *state.Store, limit int) (any, report, error) {
	var r report
	page, err := db.ListCronHistory(ctx, limit)
	if err != nil {
		return nil, r, errors.New("recorded one-time task history is unavailable in this snapshot")
	}
	r.add("One-time task results (snapshot, names and output omitted)")
	if len(page.Items) > 0 {
		r.add("ID", "Scheduled for", "Result", "Exit", "Late")
		for _, task := range page.Items {
			r.add(strconv.FormatInt(task.ID, 10), task.RunAt, task.Result, cell(task.ExitCode), yesNo(task.Late))
		}
	}
	r.add(fmt.Sprintf("Showing %d of %d recorded results", len(page.Items), page.Total))
	return page, r, nil
}

func organization(ctx context.Context, db *state.Store, c command) (any, report, error) {
	var r report
	teams, err := db.ListTeams(ctx)
	if err != nil {
		return nil, r, err
	}
	if c.apps.Team != "" {
		found := false
		for _, t := range teams {
			if t.Slug == c.apps.Team {
				found = true
				break
			}
		}
		if !found {
			return nil, r, fmt.Errorf("No team named '%s'. List the teams with 'noust-go team list'.", c.apps.Team)
		}
	}
	inv, err := db.InventoryCounts(ctx, c.name)
	if err != nil {
		return nil, r, err
	}
	items := []object{}
	switch c.name {
	case "team":
		projects, err := db.ListProjects(ctx, "")
		if err != nil {
			return nil, r, err
		}
		count := make(map[int64]int)
		for _, p := range projects {
			count[p.TeamID]++
		}
		r.add("Team", "Name", "Members", "Projects", "Applications", "Created")
		for _, t := range teams {
			resources, members := inv.Resources(t.ID), inv.Members(t.ID)
			items = append(items, object{
				"id": t.ID, "slug": t.Slug, "name": t.Name, "created_at": t.CreatedAt, "created_by": t.CreatedBy,
				"members": members, "projects": count[t.ID], "resources": resources,
			})
			created := time.Unix(int64(t.CreatedAt), 0).Format("2006-01-02 15:04")
			r.add(t.Slug, t.Name, cell(members), strconv.Itoa(count[t.ID]), cell(resources["apps"]), created)
		}
	case "project":
		projects, err := db.ListProjects(ctx, c.apps.Team)
		if err != nil {
			return nil, r, err
		}
		r.add("Team", "Project", "Name", "Environments", "Applications")
		for _, p := range projects {
			resources := inv.Resources(p.ID)
			items = append(items, object{
				"id": p.ID, "team": p.Team, "team_id": p.TeamID, "slug": p.Slug, "name": p.Name,
				"created_at": p.CreatedAt, "created_by": p.CreatedBy, "environments": p.Environments,
				"resources": resources,
			})
			stages := strings.Join(p.Environments, ", ")
			if stages == "" {
				stages = "-"
			}
			r.add(p.Team, p.Slug, p.Name, stages, cell(resources["apps"]))
		}
	case "environment":
		stages, err := db.ListEnvironments(ctx, c.apps.Team, c.apps.Project)
		if err != nil {
			return nil, r, err
		}
		r.add("Team", "Project", "Environment", "Name", "Applications")
		for _, e := range stages {
			resources := inv.Resources(e.ID)
			items = append(items, object{
				"id": e.ID, "team": e.Team, "project": e.Project, "project_id": e.ProjectID,
				"slug": e.Slug, "name": e.Name, "created_at": e.CreatedAt, "created_by": e.CreatedBy,
				"resources": resources,
			})
			r.add(e.Team, e.Project, e.Slug, e.Name, cell(resources["apps"]))
		}
	}
	return object{c.name + "s": items}, r, nil
}
