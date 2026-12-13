// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesinfo

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	timeline     = "/api/system/changelog"
	detail       = "/api/system/release-notes"
	versionError = `String should match pattern '^\d+\.\d+\.\d+$'`
)

// Wrap must be mounted inside the authenticated viewer gate, which resolves
// /api/v1 aliases before dispatching canonical, whole-viewer reads.
func Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path != timeline && path != detail {
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Noust-Notes-Source", "bundled-upstream")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(w, 405, "validation_error", "Method Not Allowed", nil)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			fail(w, 400, "validation_error", "Malformed query", nil)
			return
		}
		releases, err := packaged()
		if err != nil {
			fail(w, 503, "internal", "Bundled upstream notes unavailable", nil)
			return
		}
		data, fields := releases.lookup(path, q)
		if len(fields) > 0 {
			fail(w, 422, "validation_error", "Validation failed", fields)
			return
		}
		write(w, 200, data)
	})
}

func (c catalog) lookup(path string, q url.Values) (any, map[string]string) {
	// Match Starlette's last scalar value for repeated query keys.
	last := func(key string) string {
		values := q[key]
		return values[len(values)-1]
	}
	if path == detail {
		if !q.Has("version") {
			return nil, map[string]string{"version": "Field required"}
		}
		v := last("version")
		if _, ok := parseVersion(v); !ok {
			return nil, map[string]string{"version": versionError}
		}
		return c.release(v), nil
	}
	fields := map[string]string{}
	var since *version
	if q.Has("since") {
		if v, ok := parseVersion(last("since")); ok {
			since = &v
		} else {
			fields["since"] = versionError
		}
	}
	limit := 10
	if q.Has("limit") {
		n, problem := parseLimit(last("limit"))
		if problem != "" {
			fields["limit"] = problem
		}
		limit = n
	}
	if len(fields) != 0 {
		return nil, fields
	}
	return c.list(since, limit), nil
}

// The upstream integer validator accepts decimal strings with optional
// separators and an all-zero fractional part, but never rounds a fraction.
var integer = regexp.MustCompile(`^[+-]?[0-9](_?[0-9])*(\.0+)?$`)

func parseLimit(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if !integer.MatchString(raw) {
		return 0, "Input should be a valid integer, unable to parse string as an integer"
	}
	digits, _, _ := strings.Cut(raw, ".")
	digits = strings.ReplaceAll(digits, "_", "")
	digits = strings.TrimLeft(strings.TrimPrefix(digits, "+"), "0")
	if digits == "" || strings.HasPrefix(digits, "-") {
		return 0, "Input should be greater than or equal to 1"
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n > 60 {
		return 0, "Input should be less than or equal to 60"
	}
	return n, ""
}

func fail(w http.ResponseWriter, status int, code, message string, fields map[string]string) {
	write(w, status, map[string]any{
		"error": code, "detail": message, "fields": fields, "hint": nil, "output": nil,
		"coded": nil, "notes_coded": []string{},
	})
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
