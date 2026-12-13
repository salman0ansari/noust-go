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

	var query url.Values
	if r.URL.RawQuery != "" {
		var err error
		query, err = url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			fail(w, 400, "validation_error", "Malformed query")
			return
		}
	}
	if path == "/api/teams" || strings.HasPrefix(path, "/api/teams/") || path == "/api/projects" || path == "/api/environments" || path == "/api/auth/roles" {
		p.organization(w, r, query)
		return
	}
	switch path {
	case "/api/apps":
		p.apps(w, r, query)
	case "/api/tags":
		p.tags(w, r)
	case "/api/deployments":
		p.deployments(w, r, query)
	case "/api/apps/native-sites":
		// Reserved collection, not an application called 'native-sites'.
		notFound(w)
	default:
		if rest, ok := strings.CutPrefix(path, "/api/apps/"); ok {
			domain, suffix, _ := strings.Cut(rest, "/")
			if domain != "" && suffix == "runs" {
				p.appRuns(w, r, domain)
				return
			}
			if domain != "" && (suffix == "source-options" || suffix == "update-schedule" || suffix == "webhook/received") {
				p.appTrigger(w, r, domain, suffix, query)
				return
			}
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

func (p *panel) apps(w http.ResponseWriter, r *http.Request, q url.Values) {
	var f state.AppFilter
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
	if !p.available(w) {
		return
	}
	// An explicit empty slug cannot match an owner. In the store API
	// the empty string means "no filter", so keep the two cases distinct.
	if (q.Has("team") && f.Team == "") ||
		(q.Has("project") && f.Project == "") || (q.Has("environment") && f.Environment == "") {
		respond(w, 200, state.AppList{Apps: []state.AppInfo{}})
		return
	}
	result, err := p.db.ListApps(r.Context(), f)
	if err != nil {
		storeError(w, err)
		return
	}
	respond(w, 200, result)
}

func (p *panel) tags(w http.ResponseWriter, r *http.Request) {
	if !p.available(w) {
		return
	}
	groups, err := p.db.ListTagGroups(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	respond(w, 200, struct {
		Tags  []state.TagGroup `json:"tags"`
		Total int              `json:"total"`
	}{groups, len(groups)})
}

func (p *panel) appRuns(w http.ResponseWriter, r *http.Request, domain string) {
	if !p.available(w) {
		return
	}
	info, err := p.db.GetAppRuns(r.Context(), domain)
	switch {
	case errors.Is(err, state.ErrInvalidFilter):
		fail(w, 400, "validationerror", "Invalid application or unavailable run form")
	case errors.Is(err, state.ErrNotFound):
		notFound(w)
	case err != nil:
		storeError(w, err)
	default:
		w.Header().Set("X-Noust-App-Runs-Source", "snapshot")
		respond(w, 200, info)
	}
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
	var app state.AppInfo
	if suffix == "" {
		app, err = p.db.GetApp(r.Context(), domain)
	} else {
		// Tags and webhook history both require an existing app, but never
		// need its service or latest-deployment projection.
		app.Domain, app.Tags, err = p.db.GetAppTags(r.Context(), domain)
	}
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
		respond(w, 200, struct {
			Domain  string   `json:"domain"`
			MaxTags int      `json:"max_tags"`
			Tags    []string `json:"tags"`
		}{app.Domain, 16, app.Tags})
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
		respond(w, 200, struct {
			Items []delivery `json:"items"`
			Total int        `json:"total"`
		}{items, len(items)})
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

// json.Encoder writes directly from its compact encoding buffer. Avoid
// a second payload-sized copy (json.Marshal) while preserving the original
// body bytes and the 500 response on encoding failure.
type jsonResponse struct {
	w      http.ResponseWriter
	status int
}

func (out *jsonResponse) Write(p []byte) (int, error) {
	if out.status != 0 {
		out.w.WriteHeader(out.status)
		out.status = 0
	}
	// The only raw newline in compact JSON is Encoder's terminator.
	end := len(p)
	if end > 0 && p[end-1] == '\n' {
		end--
	}
	n, err := out.w.Write(p[:end])
	if n == end {
		n = len(p)
	}
	return n, err
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	out := &jsonResponse{w: w, status: status}
	if err := json.NewEncoder(out).Encode(data); err != nil && out.status != 0 {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"internal","detail":"Could not encode response","hint":null,"fields":null}`))
	}
}
