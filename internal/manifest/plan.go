// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Plan is only a redacted dry-run report. Its digest identifies displayed
// decisions, not executable state, original input, or authorization to apply.
type Plan struct {
	Empty     bool           `json:"empty"`
	Digest    string         `json:"digest"`
	Actions   []Action       `json:"actions"`
	Warnings  []string       `json:"warnings"`
	Unmanaged []string       `json:"unmanaged"`
	Counts    map[string]int `json:"counts"`
}

type Action struct {
	Kind       string `json:"kind"`
	Target     string `json:"target"`
	Summary    string `json:"summary"`
	Elevated   bool   `json:"elevated"`
	Unverified bool   `json:"unverified"`
	Server     string `json:"server,omitempty"`
}

var order = []string{
	"server.team", "server.labels", "project.create", "environment.create",
	"app.create", "app.move", "app.branch", "app.limits", "app.health", "app.domain",
	"app.database", "app.env", "app.backups", "cron.set", "cron.state", "placement.set",
}

type preview struct {
	Plan
	server string
}

func (p *preview) prefix(target string) string {
	if p.server != "" {
		return p.server + ":" + target
	}
	return target
}
func (p *preview) add(kind, target, summary string, unverified bool) {
	p.Actions = append(p.Actions, Action{Kind: kind, Target: p.prefix(target), Server: p.server, Summary: summary,
		Elevated: kind == "server.team" || kind == "app.env" || kind == "cron.set", Unverified: unverified})
}
func (p *preview) warn(text string) {
	if p.server != "" {
		text = p.server + ": " + text
	}
	p.Warnings = append(p.Warnings, text)
}

func (p *preview) finish() Plan {
	slices.Sort(p.Unmanaged)
	p.Unmanaged = slices.Compact(p.Unmanaged)
	// Stable within each action family, including caller document order.
	slices.SortStableFunc(p.Actions, func(a, b Action) int { return slices.Index(order, a.Kind) - slices.Index(order, b.Kind) })
	p.Empty = len(p.Actions) == 0
	listed := make([][4]any, 0, len(p.Actions))
	for _, a := range p.Actions {
		p.Counts[a.Kind]++
		listed = append(listed, [4]any{a.Kind, a.Target, a.Summary, a.Elevated})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// The tuple consists entirely of valid strings and booleans.
	_ = enc.Encode(listed)
	sum := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}))
	p.Digest = hex.EncodeToString(sum[:])
	return p.Plan
}

// Preview implements the non-destructive, no-secret-comparison mode. It
// compares no variable values, even for literal variables. Jobs are compared
// only for groups with declared jobs. Missing fleet data is not an empty fleet.
func (d *Document) Preview(in Inventory) (Plan, error) {
	if d == nil || !d.valid {
		return Plan{}, invalid("manifest", "document has not been validated")
	}
	p := preview{Plan: Plan{Actions: []Action{}, Warnings: []string{}, Unmanaged: []string{}, Counts: map[string]int{}}}
	p.fleet(d, in)
	groups := []string{""}
	apps := make(map[string][]application)
	jobs := make(map[string][]desiredJob)
	for _, a := range d.apps {
		if !slices.Contains(groups, a.server) {
			groups = append(groups, a.server)
		}
		apps[a.server] = append(apps[a.server], a)
	}
	for _, j := range d.jobs {
		if !slices.Contains(groups, j.server) {
			groups = append(groups, j.server)
		}
		jobs[j.server] = append(jobs[j.server], j)
	}
	for _, server := range groups {
		p.server = server
		g, projects := in.Local, d.projects
		if server != "" {
			g, projects = in.Remotes[server], nil
			if g == nil {
				p.warn("no authorized offline inventory for this server; what the manifest puts on it is not planned")
				continue
			}
		}
		if server == "" || len(apps[server]) != 0 {
			if g == nil || g.Teams == nil || g.Projects == nil || g.Applications == nil {
				return Plan{}, invalid("inventory", "complete teams, projects and applications are required")
			}
			p.group(g, projects, apps[server])
		}
		p.cron(g, jobs[server])
	}
	return p.finish(), nil
}

func (p *preview) group(g *Group, projects []project, apps []application) {
	existing := map[string]map[string]bool{}
	for k, envs := range g.Projects {
		set := map[string]bool{}
		for _, slug := range envs {
			set[slug] = true
		}
		existing[k] = set
	}
	ensure := func(team, slug string, envs []string) {
		location := team + "/" + slug
		if existing[location] == nil {
			if !g.Teams[team] {
				p.warn(fmt.Sprintf("%s: the team '%s' does not exist, or you do not belong to it (an administrator creates teams)", location, team))
				return
			}
			existing[location] = map[string]bool{"production": true}
			p.add("project.create", location, "create the project "+location+" (with its production environment)", false)
		}
		for _, env := range envs {
			if env != "" && !existing[location][env] {
				existing[location][env] = true
				p.add("environment.create", location+"/"+env, "create the environment "+env+" in "+location, false)
			}
		}
	}
	for _, project := range projects {
		ensure(project.team, project.slug, project.environments)
	}
	named := map[string]bool{}
	for _, a := range apps {
		named[a.domain] = true
		if a.team != "" && a.project != "" {
			ensure(a.team, a.project, []string{a.environment})
		}
		if found, ok := g.Applications[a.domain]; ok {
			p.existing(a, found)
		} else {
			p.create(a)
		}
	}
	for domain := range g.Applications {
		if !named[domain] {
			p.Unmanaged = append(p.Unmanaged, p.prefix(domain))
		}
	}
}

// An upstream source can contain userinfo or a signed URL. Do not reflect
// those, filesystem paths or arbitrary source text back into operator logs.
func visibleSource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "[redacted source]"
	}
	return raw
}
func (p *preview) create(a application) {
	if a.source == "" && a.recipe == "" {
		p.warn(a.domain + ": it does not exist and the manifest gives no source or recipe to create it from")
		return
	}
	source := a.source
	if a.recipe != "" {
		source = "the recipe " + a.recipe
	}
	summary := "deploy " + a.domain + " from " + source
	if a.branch != "" {
		summary += " (" + a.branch + ")"
	}
	if len(a.names) > 0 {
		summary += fmt.Sprintf(" with %d variables", len(a.names))
	}
	where := []string{}
	for _, part := range []string{a.team, a.project, a.environment} {
		if part != "" {
			where = append(where, part)
		}
	}
	if len(where) > 0 {
		summary += " in " + strings.Join(where, "/")
	}
	p.add("app.create", a.domain, summary, a.references != 0)
	p.followers(a, App{}, true)
}

func eq(a, b *int) bool { return a == b || a != nil && b != nil && *a == *b }
func or(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
func repr(value string) string {
	if value == "" {
		return "None"
	}
	quote := "'"
	if strings.Contains(value, "'") && !strings.Contains(value, `"`) {
		quote = `"`
	}
	return quote + strings.NewReplacer("\\", "\\\\", quote, "\\"+quote).Replace(value) + quote
}
func (p *preview) existing(a application, b App) {
	warn := func(field, have, want string) {
		p.warn(fmt.Sprintf("%s: the %s is %s and the manifest says %s; it cannot change once deployed, so it is left as it is", a.domain, field, have, want))
	}
	if a.source != "" && a.sourceID != sha256.Sum256([]byte(b.Source)) {
		old := "None"
		if b.Source != "" {
			old = repr(visibleSource(b.Source))
		}
		warn("source", old, repr(a.source))
	}
	if a.appType != "auto" && a.appType != b.Type {
		warn("type", repr(b.Type), repr(a.appType))
	}
	if a.port != nil && !eq(a.port, b.Port) {
		old := "None"
		if b.Port != nil {
			old = strconv.Itoa(*b.Port)
		}
		warn("port", old, strconv.Itoa(*a.port))
	}
	location := func(team, project, environment string) string {
		return or(team, "None") + "/" + or(project, "None") + "/" + or(environment, "None")
	}
	from := location(b.Team, b.Project, b.Environment)
	to := location(or(a.team, b.Team), or(a.project, b.Project), or(a.environment, b.Environment))
	if from != to {
		p.add("app.move", a.domain, "move it from "+from+" to "+to, false)
	}
	if a.branch != "" && a.branch != b.Branch {
		p.add("app.branch", a.domain, "follow the branch "+a.branch+" (now "+or(b.Branch, "none")+")", false)
	}
	if v := a.limits; v != nil && (!eq(v.MemoryMB, b.Limits.MemoryMB) || !eq(v.CPUPercent, b.Limits.CPUPercent) || !eq(v.TasksMax, b.Limits.TasksMax)) {
		p.add("app.limits", a.domain, "set its memory, CPU and task limits", false)
	}
	if v := a.health; v != nil && (v.Path != b.Health.Path || v.Expect != b.Health.Expect || !eq(v.Timeout, b.Health.Timeout)) {
		p.add("app.health", a.domain, "set what its health gate asks", false)
	}
	if len(a.names) > 0 {
		summary := "set the variables " + strings.Join(a.names[:min(6, len(a.names))], ", ")
		if len(a.names) > 6 {
			summary += fmt.Sprintf(" and %d more", len(a.names)-6)
		}
		p.add("app.env", a.domain, summary, true)
	}
	p.followers(a, b, false)
}

func engine(name string) string {
	name = strings.ToLower(name)
	switch name {
	case "pg", "postgres", "pgsql":
		return "postgresql"
	case "maria", "mariadb":
		return "mysql"
	case "mongo", "mongod":
		return "mongodb"
	case "valkey", "valkey-server", "redis-server":
		return "redis"
	case "ch", "click-house":
		return "clickhouse"
	}
	return name
}

func (p *preview) followers(a application, b App, newApp bool) {
	existing := map[string]bool{}
	for _, v := range b.Aliases {
		existing[v] = true
	}
	for _, alias := range a.aliases {
		if !existing[alias] {
			p.add("app.domain", a.domain, "answer on "+alias, false)
		}
	}
	dbs := map[Database]bool{}
	for _, db := range b.Databases {
		db.Engine = engine(db.Engine)
		dbs[db] = true
		dbs[Database{Engine: db.Engine}] = true
	}
	for i, db := range a.databases {
		if newApp && i == 0 {
			continue
		}
		db.Engine = engine(db.Engine)
		if dbs[db] {
			continue
		}
		summary := "create a " + db.Engine + " database for it"
		if db.Name != "" {
			summary += " named " + db.Name
		}
		p.add("app.database", a.domain, summary, false)
	}
	if desired := a.backups; desired != nil {
		verb := "create"
		if actual := b.Backups; actual != nil {
			if actual.Schedule == desired.Schedule && eq(actual.RetentionCount, desired.RetentionCount) && eq(actual.RetentionDays, desired.RetentionDays) && actual.IncludeDatabases == desired.IncludeDatabases {
				return
			}
			verb = "change"
		}
		p.add("app.backups", a.domain, verb+" its backup schedule ("+desired.Schedule+")", false)
	}
}

func (p *preview) fleet(d *Document, in Inventory) {
	if len(d.servers) == 0 && len(d.placements) == 0 {
		return
	}
	if in.Nodes == nil {
		p.warn("the fleet cannot be read here (this server is not a central, or the token may not see it): the servers and placements of the manifest are not planned")
		return
	}
	for _, server := range d.servers {
		actual, found := in.Nodes[server.name]
		if !found {
			p.warn(server.name + ": no server of that name is managed here; register it with 'noust node add' (its join code does not belong in a manifest)")
			continue
		}
		if server.team != "" && server.team != actual.Team {
			p.add("server.team", server.name, "give the server to the team "+server.team+" (now "+or(actual.Team, "nobody")+")", false)
		}
		changed := []string{}
		for k, v := range server.labels {
			if current, found := actual.Labels[k]; !found || v != current {
				changed = append(changed, k)
			}
		}
		if len(changed) > 0 {
			slices.Sort(changed)
			p.add("server.labels", server.name, "set the labels "+strings.Join(changed, ", "), false)
		}
	}
	if len(d.placements) == 0 {
		return
	}
	if in.Placements == nil {
		p.warn("the placements cannot be read here (the fleet is the administrator's): those of the manifest are not planned")
		return
	}
	for _, v := range d.placements {
		unknown := []string{}
		for _, name := range v.Nodes {
			if _, ok := in.Nodes[name]; !ok {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			p.warn(v.domain + ": placed on " + strings.Join(unknown, ", ") + ", which this central does not manage")
		}
		verb := "place"
		if actual, found := in.Placements[v.domain]; found {
			if samePlacement(v.Placement, actual) {
				continue
			}
			verb = "change the placement of"
		}
		summary := verb + " " + v.domain
		if len(v.Nodes) > 0 {
			summary += " on " + strings.Join(v.Nodes, ", ")
		}
		p.add("placement.set", v.domain, summary, false)
	}
}
func samePlacement(a, b Placement) bool {
	if a.Nodes != nil {
		left, right := slices.Clone(a.Nodes), slices.Clone(b.Nodes)
		slices.Sort(left)
		slices.Sort(right)
		if !slices.Equal(left, right) {
			return false
		}
	}
	return (a.Labels == nil || maps.Equal(a.Labels, b.Labels)) && a.Serial == b.Serial && eq(a.MaxFailures, b.MaxFailures) && a.Canary == b.Canary && a.RollbackOnFailure == b.RollbackOnFailure
}

func (p *preview) cron(g *Group, jobs []desiredJob) {
	if len(jobs) == 0 {
		return
	}
	if g.Jobs == nil {
		p.warn("the cron jobs cannot be read here (they belong to the whole server): those of the manifest are not planned")
		return
	}
	named := map[string]bool{}
	for _, j := range jobs {
		named[j.name] = true
		existing, ok := g.Jobs[j.name]
		if !ok {
			p.add("cron.set", j.name, "create the cron job "+j.name+" ("+j.Calendar+")", false)
		} else if diff := jobChanges(j.Job, existing); len(diff) > 0 {
			p.add("cron.set", j.name, "change the cron job "+j.name+" ("+strings.Join(diff, ", ")+")", false)
		}
		if j.Enabled != (!ok || existing.Enabled) {
			state := "off"
			if j.Enabled {
				state = "on"
			}
			p.add("cron.state", j.name, "switch the cron job "+j.name+" "+state, false)
		}
	}
	for name := range g.Jobs {
		if !named[name] {
			p.Unmanaged = append(p.Unmanaged, p.prefix("cron:"+name))
		}
	}
}

func jobChanges(a, b Job) []string {
	changed := []string{}
	if a.Command != b.Command {
		changed = append(changed, "command")
	}
	calendar := map[string]string{"hourly": "*-*-* *:00:00", "daily": "*-*-* 00:00:00", "weekly": "Mon *-*-* 00:00:00", "monthly": "*-*-01 00:00:00"}
	if a.Calendar != b.Calendar && or(calendar[a.Calendar], a.Calendar) != b.Calendar {
		changed = append(changed, "schedule")
	}
	if a.User != "" && a.User != b.User {
		changed = append(changed, "user")
	}
	if a.Directory != "" && a.Directory != b.Directory {
		changed = append(changed, "working directory")
	}
	if a.App != "" && a.App != b.App {
		changed = append(changed, "application")
	}
	if a.Timeout != nil && !eq(a.Timeout, b.Timeout) {
		changed = append(changed, "timeout")
	}
	if a.Service != "" && a.Service != b.Service {
		changed = append(changed, "service")
	}
	return changed
}
