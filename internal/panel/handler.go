// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package panel serves the read-only application inventory and the bundled
// Noust console. Mount it only behind the loopback server's authentication,
// permission, path/version and browser security middleware. The store is a
// whole-instance snapshot; it must never back team-scoped credentials.
package panel

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/contract"
	"github.com/salman0ansari/noust-go/internal/state"
)

// Noust 4.3.0 (7dc982b8) available_types(), limited to the three fields
// returned by list_app_types. Metadata for the existing console's labels,
// not a deployment capability or an executable plugin registry.
//
//go:embed types.json
var typeCatalog []byte

type panel struct {
	db     *state.Store
	assets fs.FS
}

// New returns the inner handler. assets must be the trusted static build,
// rooted at index.html, not an application directory or the source tree.
func New(db *state.Store, assets fs.FS) http.Handler {
	return &panel{db: db, assets: assets}
}

func (p *panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	path := r.URL.Path
	// Never clean or redirect ambiguous paths after the security boundary
	// has already decided whether authentication was required.
	if path == "" || path[0] != '/' || strings.ContainsAny(path, "\\\x00") ||
		!validPath(path) ||
		strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
		fail(w, 400, "validation_error", "Invalid path")
		return
	}
	first, _, _ := strings.Cut(path[1:], "/")
	switch first {
	case "api", "health":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(w, 405, "validation_error", "Method Not Allowed")
			return
		}
		if path == "/health" {
			// Liveness of this HTTP service, not the host's system health.
			respond(w, 200, map[string]string{"status": "healthy", "service": "noust-web"})
			return
		}
		if strings.HasPrefix(path, "/api/") {
			p.api(w, r, path)
			return
		}
		notFound(w)
	case "events", "hooks", "ws":
		notFound(w)
	default:
		p.static(w, r)
	}
}

func validPath(path string) bool {
	if path == "/" {
		return true
	}
	relative := strings.TrimSuffix(path[1:], "/")
	// fs.ValidPath accepts "." for its own root, but URLs must not.
	return relative != "." && fs.ValidPath(relative)
}

func (p *panel) api(w http.ResponseWriter, r *http.Request, path string) {
	if path == "/api/openapi.json" {
		contract.Serve(w)
		return
	}
	if path == "/api/apps/types" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(typeCatalog)
		return
	}

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, 400, "validation_error", "Malformed query")
		return
	}
	if path == "/api/teams" || strings.HasPrefix(path, "/api/teams/") || path == "/api/projects" || path == "/api/environments" || path == "/api/auth/roles" {
		p.organization(w, r, query)
		return
	}
	switch path {
	case "/api/apps", "/api/tags":
		p.apps(w, r, query, path == "/api/tags")
	case "/api/deployments":
		p.deployments(w, r, query)
	case "/api/apps/native-sites":
		// Reserved collection, not an application called 'native-sites'.
		notFound(w)
	default:
		if rest, ok := strings.CutPrefix(path, "/api/apps/"); ok {
			domain, suffix, _ := strings.Cut(rest, "/")
			if domain != "" && !strings.HasSuffix(rest, "/") &&
				(suffix == "" || suffix == "tags" || suffix == "webhook/deliveries") {
				p.app(w, r, domain, suffix)
				return
			}
		}
		if id, ok := strings.CutPrefix(path, "/api/deployments/"); ok && id != "" && !strings.Contains(id, "/") {
			p.deployment(w, r, id)
			return
		}
		notFound(w)
	}
}

// Scalar query parameters use their last occurrence, like Starlette.
func last(q url.Values, name string) string {
	if values := q[name]; len(values) > 0 {
		return values[len(values)-1]
	}
	return ""
}

func (p *panel) apps(w http.ResponseWriter, r *http.Request, q url.Values, tagsOnly bool) {
	var f state.AppFilter
	if !tagsOnly {
		f.Team = strings.ToLower(strings.TrimSpace(last(q, "team")))
		f.Project = strings.ToLower(strings.TrimSpace(last(q, "project")))
		f.Environment = strings.ToLower(strings.TrimSpace(last(q, "environment")))
		if q.Has("tag") {
			tag, err := state.NormalizeTag(last(q, "tag"))
			if err != nil {
				const msg = "Not a valid application tag"
				respond(w, 400, failure("validationerror", msg, map[string]string{"tags": msg}))
				return
			}
			f.Tag = tag
		}
	}
	if !p.available(w) {
		return
	}
	// An explicit empty slug cannot match an owner. In the store API
	// the empty string means "no filter", so keep the two cases distinct.
	if !tagsOnly && ((q.Has("team") && f.Team == "") ||
		(q.Has("project") && f.Project == "") || (q.Has("environment") && f.Environment == "")) {
		respond(w, 200, state.AppList{Apps: []state.AppInfo{}})
		return
	}
	result, err := p.db.ListApps(r.Context(), f)
	if err != nil {
		storeError(w, err)
		return
	}
	if !tagsOnly {
		respond(w, 200, result)
		return
	}

	// Group only the apps returned by this store, never secret tag metadata.
	type tagGroup struct {
		Tag          string   `json:"tag"`
		Applications []string `json:"applications"`
	}
	groups := map[string][]string{}
	for _, app := range result.Apps {
		for _, tag := range app.Tags {
			groups[tag] = append(groups[tag], app.Domain)
		}
	}
	tags := make([]tagGroup, 0, len(groups))
	for tag, apps := range groups {
		sort.Strings(apps)
		tags = append(tags, tagGroup{Tag: tag, Applications: apps})
	}
	sort.Slice(tags, func(i, j int) bool { return tags[i].Tag < tags[j].Tag })
	respond(w, 200, map[string]any{"tags": tags, "total": len(tags)})
}

func (p *panel) app(w http.ResponseWriter, r *http.Request, raw, suffix string) {
	domain, err := state.NormalizeDomain(raw)
	if err != nil {
		fail(w, 400, "domainerror", "Invalid domain")
		return
	}
	if !p.available(w) {
		return
	}
	app, err := p.db.GetApp(r.Context(), domain)
	if errors.Is(err, state.ErrNotFound) {
		fail(w, 404, "not_found", "Application not found: "+domain)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	switch suffix {
	case "":
		respond(w, 200, app)
	case "tags":
		respond(w, 200, map[string]any{"domain": app.Domain, "tags": app.Tags, "max_tags": 16})
	case "webhook/deliveries":
		// History only. No webhook acceptance, secret access or fetch.
		rows, err := p.db.ListRecentDeployments(r.Context(), domain)
		if err != nil {
			storeError(w, err)
			return
		}
		type delivery struct {
			ID        int64   `json:"deployment_id"`
			Status    string  `json:"status"`
			StartedAt *string `json:"started_at"`
			GitCommit *string `json:"git_commit"`
			Error     *string `json:"error"`
		}
		items := make([]delivery, 0)
		for _, row := range rows {
			if row.TriggeredBy == "webhook" {
				items = append(items, delivery{row.ID, row.Status, row.StartedAt, row.GitCommit, row.Error})
			}
		}
		respond(w, 200, map[string]any{"items": items, "total": len(items)})
	}
}

const badInteger = "Input should be a valid integer, unable to parse string as an integer"

func (p *panel) deployments(w http.ResponseWriter, r *http.Request, q url.Values) {
	f := state.DeploymentFilter{Status: last(q, "status"), Trigger: last(q, "trigger"), Limit: state.DefaultPageLimit}
	fields := map[string]string{}
	if q.Has("limit") {
		n, err := strconv.Atoi(strings.TrimSpace(last(q, "limit")))
		switch {
		case err != nil:
			fields["limit"] = badInteger
		case n < 1:
			fields["limit"] = "Input should be greater than or equal to 1"
		case n > state.MaxPageLimit:
			fields["limit"] = "Input should be less than or equal to " + strconv.Itoa(state.MaxPageLimit)
		default:
			f.Limit = n
		}
	}
	if q.Has("before_id") {
		n, err := strconv.ParseInt(strings.TrimSpace(last(q, "before_id")), 10, 64)
		if err != nil {
			fields["before_id"] = badInteger
		} else {
			f.BeforeID = &n
		}
	}
	if q.Has("status") {
		switch f.Status {
		case "queued", "running", "success", "failed", "rolled_back":
		default:
			fields["status"] = "Input should be 'queued', 'running', 'success', 'failed' or 'rolled_back'"
		}
	}
	if q.Has("trigger") {
		switch f.Trigger {
		case "panel", "cli", "webhook":
		default:
			fields["trigger"] = "Input should be 'panel', 'cli' or 'webhook'"
		}
	}
	if len(fields) > 0 {
		respond(w, 422, failure("validation_error", "Validation failed", fields))
		return
	}
	if raw := last(q, "domain"); raw != "" {
		domain, err := state.NormalizeDomain(raw)
		if err != nil {
			fail(w, 400, "domainerror", "Invalid domain")
			return
		}
		f.Domain = domain
	}
	if !p.available(w) {
		return
	}
	result, err := p.db.ListDeployments(r.Context(), f)
	if err != nil {
		storeError(w, err)
		return
	}
	respond(w, 200, result)
}

func (p *panel) deployment(w http.ResponseWriter, r *http.Request, raw string) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		respond(w, 422, failure("validation_error", "Validation failed", map[string]string{"deployment_id": badInteger}))
		return
	}
	if !p.available(w) {
		return
	}
	result, err := p.db.GetDeployment(r.Context(), id)
	if errors.Is(err, state.ErrNotFound) {
		body := failure("not_found", "Deployment not found: "+strconv.FormatInt(id, 10), nil)
		body["coded"] = map[string]any{"code": "deployments_api.not_found", "params": map[string]int64{"deployment_id": id}}
		respond(w, 404, body)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	respond(w, 200, result)
}

func (p *panel) available(w http.ResponseWriter) bool {
	if p.db == nil {
		fail(w, 503, "internal", "State store unavailable")
		return false
	}
	return true
}

func storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, state.ErrInvalidFilter) {
		fail(w, 400, "validationerror", "Invalid filter")
		return
	}
	// SQLite errors may contain schema details or absolute paths.
	fail(w, 503, "internal", "Could not read application state")
}

func failure(code, detail string, fields map[string]string) map[string]any {
	return map[string]any{
		"error": code, "detail": detail, "hint": nil, "fields": fields,
		"output": nil, "coded": nil, "notes_coded": []string{},
	}
}

func fail(w http.ResponseWriter, status int, code, detail string) {
	respond(w, status, failure(code, detail, nil))
}

func notFound(w http.ResponseWriter) {
	fail(w, 404, "not_found", "Not found")
}

func respond(w http.ResponseWriter, status int, data any) {
	body, err := json.Marshal(data)
	if err != nil {
		status = 500
		body = []byte(`{"error":"internal","detail":"Could not encode response","hint":null,"fields":null}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
