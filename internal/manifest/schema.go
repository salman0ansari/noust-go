// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"
)

// Document holds normalized preview intent. It deliberately discards variable
// values, reference targets and command text. It is not an apply artifact.
type Document struct {
	projectsOnly bool
	staticOnly   bool
	valid        bool
	projects     []project
	apps         []application
	jobs         []desiredJob
	servers      []desiredNode
	placements   []desiredPlacement
}

// Summary is safe to emit for validation-only callers.
type Summary struct {
	Version      int `json:"version"`
	Projects     int `json:"projects"`
	Applications int `json:"applications"`
	Cron         int `json:"cron"`
	Servers      int `json:"servers"`
	Placements   int `json:"placements"`
	Variables    int `json:"variables"`
	References   int `json:"references"`
}

func (d *Document) Summary() Summary {
	if d == nil || !d.valid {
		return Summary{}
	}
	result := Summary{Version: 1, Projects: len(d.projects), Applications: len(d.apps), Cron: len(d.jobs), Servers: len(d.servers), Placements: len(d.placements)}
	for _, app := range d.apps {
		result.Variables += len(app.names)
		result.References += app.references
	}
	return result
}

type project struct {
	team, slug   string
	environments []string
}
type application struct {
	sourceID                                                                    [32]byte
	domain, source, recipe, appType, branch, team, project, environment, server string
	port                                                                        *int
	names                                                                       []string
	references                                                                  int
	aliases                                                                     []string
	limits                                                                      *Limits
	health                                                                      *Health
	databases                                                                   []Database
	backups                                                                     *Backups
}
type desiredJob struct {
	name, server string
	Job
}
type desiredNode struct {
	name, team string
	labels     map[string]string
}
type desiredPlacement struct {
	domain string
	Placement
}

func (c *checker) document(raw any) *Document {
	root := c.mapping(raw, "", "version name projects applications cron servers placements", "version")
	doc := &Document{}
	if root.raw["version"] != json.Number("1") {
		c.fail("version", "expected version 1")
	}
	root.text("name", 120)
	// Projects are limited by the document size, not the application bound.
	for i, v := range root.list("projects", 0) {
		if c.err != nil {
			break
		}
		o := c.mapping(v, index("projects", i), "team project name environments", "project", "team")
		p := project{team: o.slug("team"), slug: o.slug("project"), environments: o.unique("environments", "", c.slugAt)}
		o.text("name", 80)
		doc.projects = append(doc.projects, p)
	}
	apps := map[[2]string]bool{}
	for i, v := range root.list("applications", MaxEntries) {
		if c.err != nil {
			break
		}
		path := index("applications", i)
		app := c.app(v, path)
		key := [2]string{app.server, app.domain}
		if apps[key] {
			c.fail(child(path, "domain"), "appears twice")
		}
		apps[key] = true
		doc.apps = append(doc.apps, app)
	}
	jobs := map[[2]string]bool{}
	for i, v := range root.list("cron", MaxEntries) {
		if c.err != nil {
			break
		}
		path := index("cron", i)
		job := c.job(v, path)
		key := [2]string{job.server, job.name}
		if jobs[key] {
			c.fail(child(path, "name"), "appears twice")
		}
		jobs[key] = true
		doc.jobs = append(doc.jobs, job)
	}
	nodes := map[string]bool{}
	for i, v := range root.list("servers", MaxEntries) {
		if c.err != nil {
			break
		}
		o := c.mapping(v, index("servers", i), "name labels team", "name")
		node := desiredNode{name: o.server("name"), team: o.slug("team"), labels: o.labels()}
		if nodes[node.name] {
			c.fail(o.at("name"), "appears twice")
		}
		nodes[node.name] = true
		doc.servers = append(doc.servers, node)
	}
	domains := map[string]bool{}
	for i, v := range root.list("placements", MaxEntries) {
		if c.err != nil {
			break
		}
		path := index("placements", i)
		p := c.placement(v, path)
		if domains[p.domain] {
			c.fail(child(path, "domain"), "appears twice")
		}
		domains[p.domain] = true
		doc.placements = append(doc.placements, p)
	}
	return doc
}

func (c *checker) app(raw any, path string) application {
	o := c.mapping(raw, path, "domain source recipe type branch port ssl team project environment env domains limits health databases backups server", "domain")
	a := application{
		domain: c.host(o.raw["domain"], o.at("domain")),
		source: o.text("source", 1024), recipe: o.text("recipe", 64), appType: o.text("type", 40),
		branch: o.text("branch", 255), port: o.integer("port", 1, 65535),
		team: o.slug("team"), project: o.slug("project"), environment: o.slug("environment"), server: o.server("server"),
	}
	o.boolean("ssl", true)
	if a.source != "" {
		a.sourceID = sha256.Sum256([]byte(a.source))
		a.source = visibleSource(a.source)
	}
	if a.source != "" && a.recipe != "" {
		c.fail(path, "source and recipe cannot be given together")
	}
	if a.appType == "" {
		a.appType = "auto"
	}
	a.names, a.references = o.variables()
	a.aliases = o.unique("domains", a.domain, c.host)
	if v := o.raw["limits"]; v != nil {
		sub := c.mapping(v, o.at("limits"), "memory_max_mb cpu_quota_percent tasks_max")
		a.limits = &Limits{MemoryMB: sub.integer("memory_max_mb", 64, 1048576), CPUPercent: sub.integer("cpu_quota_percent", 1, 6400), TasksMax: sub.integer("tasks_max", 16, 10000000)}
	}
	if v := o.raw["health"]; v != nil {
		sub := c.mapping(v, o.at("health"), "path expect timeout")
		a.health = &Health{Path: sub.text("path", 253), Expect: sub.text("expect", 253), Timeout: sub.integer("timeout", 5, 600)}
	}
	for i, v := range o.list("databases", 0) {
		if c.err != nil {
			break
		}
		db := c.mapping(v, index(o.at("databases"), i), "engine name env_var", "engine")
		a.databases = append(a.databases, Database{Engine: strings.ToLower(db.text("engine", 40)), Name: db.text("name", 253)})
		db.text("env_var", 253)
	}
	if v := o.raw["backups"]; v != nil {
		sub := c.mapping(v, o.at("backups"), "schedule retention_count retention_days include_databases", "schedule")
		count, days := 7, 30
		b := Backups{Schedule: sub.calendar(), IncludeDatabases: sub.boolean("include_databases", true), RetentionCount: &count, RetentionDays: &days}
		if _, set := sub.raw["retention_count"]; set {
			b.RetentionCount = sub.integer("retention_count", 1, 365)
		}
		if _, set := sub.raw["retention_days"]; set {
			b.RetentionDays = sub.integer("retention_days", 1, 3650)
		}
		a.backups = &b
	}
	return a
}

func (o object) variables() ([]string, int) {
	raw := o.raw["env"]
	if raw == nil {
		return nil, 0
	}
	m, ok := raw.(map[string]any)
	if !ok || len(m) > MaxVariables {
		o.fail(o.at("env"), "expected a mapping of at most 200 variables")
		return nil, 0
	}
	names, refs := keys(m), 0
	for _, name := range names {
		if !envPattern.MatchString(name) {
			o.fail(o.at("env"), "invalid variable name")
			break
		}
		path := child(o.at("env"), name)
		switch val := m[name].(type) {
		case bool, json.Number, string:
			// Values are intentionally not retained in this preview.
		case map[string]any:
			if len(val) != 1 {
				o.fail(path, "needs exactly one of from_env and from_file")
				break
			}
			for k, v := range val {
				if k != "from_env" && k != "from_file" {
					o.fail(path, "unknown variable reference")
					break
				}
				o.textAt(v, child(path, k), 1024)
				refs++
			}
		default:
			o.fail(path, "invalid variable")
		}
		if o.err != nil {
			break
		}
	}
	return names, refs
}

func (o object) labels() map[string]string {
	raw := o.raw["labels"]
	if raw == nil {
		return nil
	}
	m, ok := raw.(map[string]any)
	if !ok || len(m) > MaxLabels {
		o.fail(o.at("labels"), "expected a mapping of at most 16 labels")
		return nil
	}
	labels := map[string]string{}
	for _, k := range keys(m) {
		v := m[k]
		var value string
		switch x := v.(type) {
		case string:
			value = x
		case bool:
			value = strconv.FormatBool(x)
		case json.Number:
			value = x.String()
			if strings.ContainsAny(value, ".eE") {
				f, err := strconv.ParseFloat(value, 64)
				if err != nil {
					o.fail(o.at("labels"), "invalid label number")
					return nil
				}
				mode := byte('f')
				if f >= 1e16 || f <= -1e16 || (f != 0 && f < 1e-4 && f > -1e-4) {
					mode = 'e'
				}
				value = strconv.FormatFloat(f, mode, -1, 64)
				if !strings.ContainsAny(value, ".e") {
					value += ".0"
				}
			} else if value == "-0" {
				value = "0"
			}
		case nil:
			value = "None" // Python's str(None)
		default:
			o.fail(o.at("labels"), "invalid label")
			return nil
		}
		if !labelKeyPattern.MatchString(k) || !labelValuePattern.MatchString(value) {
			o.fail(o.at("labels"), "invalid label")
			return nil
		}
		labels[k] = value
	}
	return labels
}

func (c *checker) placement(raw any, path string) desiredPlacement {
	o := c.mapping(raw, path, "domain servers labels serial max_failures canary rollback_on_failure", "domain")
	p := desiredPlacement{domain: c.host(o.raw["domain"], o.at("domain")), Placement: Placement{
		Nodes: o.unique("servers", "", c.node), Labels: o.labels(), MaxFailures: o.integer("max_failures", 0, 1000),
		Canary: o.server("canary"), RollbackOnFailure: o.boolean("rollback_on_failure", true),
	}}
	if s, ok := o.raw["serial"].(string); ok {
		if !percentPattern.MatchString(s) {
			c.fail(o.at("serial"), "expected an integer count or a percentage from 1% to 100%")
		}
		p.Serial = s
	} else if n := o.integer("serial", 1, 1000); n != nil {
		p.Serial = strconv.Itoa(*n)
	}
	return p
}

func (c *checker) job(raw any, path string) desiredJob {
	o := c.mapping(raw, path, "name command schedule user working_directory app timeout service enabled server", "command", "name")
	j := desiredJob{name: strings.ToLower(o.text("name", 63)), server: o.server("server"), Job: Job{
		Command: CommandFingerprint(o.text("command", 4096)), Calendar: o.calendar(),
		User: o.text("user", 64), Directory: o.text("working_directory", 1024),
		Timeout: o.integer("timeout", 1, 86400), Service: o.text("service", 64), Enabled: o.boolean("enabled", true),
	}}
	if !jobPattern.MatchString(j.name) {
		c.fail(o.at("name"), "invalid job name")
	}
	if j.Directory != "" && !strings.HasPrefix(j.Directory, "/") {
		c.fail(o.at("working_directory"), "must be an absolute path")
	}
	if o.raw["app"] != nil {
		j.App = c.host(o.raw["app"], o.at("app"))
	}
	return j
}
