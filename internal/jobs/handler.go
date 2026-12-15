// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package jobs exposes a redacted view of job history in a closed snapshot.
// Mount only behind the loopback viewer gate, never for a team or project
// credential. This package does not run jobs or inspect a running machine.
package jobs

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

// Wrap receives canonical paths and authenticated whole-snapshot reads
// from gate.New. Reserved actions and subresources stay with the fallback.
func Wrap(db *state.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		id, detail := strings.CutPrefix(path, "/api/jobs/")
		if path != "/api/jobs" && path != "/api/operations/active" &&
			(!detail || id == "" || strings.Contains(id, "/") || reserved(id)) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Noust-Job-Source", "snapshot")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(w, 405, "validation_error", "Method Not Allowed")
			return
		}
		if path == "/api/operations/active" {
			// web/operations.py keeps these in process memory only.
			fail(w, 501, "not_implemented", "Live operations are unavailable in a snapshot")
			return
		}
		if db == nil {
			fail(w, 503, "internal", "State store unavailable")
			return
		}
		switch path {
		case "/api/jobs":
			history(w, r, db)
		case "/api/jobs/active":
			items, err := db.ListActiveJobs(r.Context())
			list(w, items, len(items), err)
		default:
			item, err := db.GetJob(r.Context(), id)
			switch {
			case errors.Is(err, state.ErrInvalidFilter):
				fail(w, 400, "validationerror", "Invalid job id")
			case errors.Is(err, state.ErrNotFound):
				fail(w, 404, "not_found", "Job not found")
			case err != nil:
				unavailable(w)
			default:
				write(w, 200, response(item))
			}
		}
	})
}

func reserved(id string) bool {
	switch id {
	case "queue", "update", "update-many", "rollback", "delete", "backup", "cert", "cleanup":
		return true
	}
	return false
}

func history(w http.ResponseWriter, r *http.Request, db *state.Store) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, 400, "validation_error", "Malformed query")
		return
	}
	// As in Starlette, the last value wins for scalar parameters.
	last := func(key string) string {
		if values := q[key]; len(values) > 0 {
			return values[len(values)-1]
		}
		return ""
	}
	f := state.JobFilter{Status: last("status"), Domain: last("domain")}
	if q.Has("limit") {
		n, err := strconv.Atoi(strings.TrimSpace(last("limit")))
		var problem string
		switch {
		case err != nil:
			problem = "Input should be a valid integer, unable to parse string as an integer"
		case n < 1:
			problem = "Input should be greater than or equal to 1"
		case n > state.MaxJobLimit:
			problem = "Input should be less than or equal to " + strconv.Itoa(state.MaxJobLimit)
		}
		if problem != "" {
			body := failure("validation_error", "Validation failed")
			body["fields"] = map[string]string{"limit": problem}
			write(w, 422, body)
			return
		}
		f.Limit = n
	}
	items, active, err := db.ListJobs(r.Context(), f)
	if errors.Is(err, state.ErrInvalidFilter) {
		body := failure("validationerror", "Unknown job status")
		body["hint"] = "Use one of: pending, running, completed, failed, cancelled."
		write(w, 400, body)
		return
	}
	list(w, items, active, err)
}

func list(w http.ResponseWriter, items []state.JobRecord, active int, err error) {
	if err != nil {
		unavailable(w)
		return
	}
	out := JobListResponse{Jobs: make([]JobResponse, len(items)), Total: len(items), Active: active}
	for i, j := range items {
		out.Jobs[i] = response(j)
	}
	write(w, 200, out)
}

func unavailable(w http.ResponseWriter) {
	fail(w, 503, "internal", "Could not read job history from this snapshot")
}

func failure(code, detail string) map[string]any {
	return map[string]any{
		"error": code, "detail": detail, "hint": nil, "fields": nil,
		"output": nil, "coded": nil, "notes_coded": []string{},
	}
}

func fail(w http.ResponseWriter, status int, code, detail string) {
	write(w, status, failure(code, detail))
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
