// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package notifications serves only recorded delivery metadata from a
// private snapshot. Mount inside the authenticated whole-snapshot gate.
package notifications

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

type HistoryResponse struct {
	Snapshot bool `json:"snapshot"`
	state.DeliveryHistory
}

// Wrap expects canonical paths after authentication and version mapping.
// Send, retry, sweep, channel administration and live queues are unsupported.
func Wrap(db *state.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/notifications/deliveries" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Noust-Notification-Source", "snapshot")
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
		// As in Starlette, the final value wins for scalar query parameters.
		last := func(name string) *string {
			values := q[name]
			if len(values) == 0 {
				return nil
			}
			return &values[len(values)-1]
		}
		f := state.DeliveryFilter{State: last("state"), Channel: last("channel")}
		if raw := last("limit"); raw != nil {
			n, err := strconv.Atoi(strings.TrimSpace(*raw))
			var problem string
			switch {
			case err != nil:
				problem = "Input should be a valid integer, unable to parse string as an integer"
			case n < 1:
				problem = "Input should be greater than or equal to 1"
			case n > state.MaxDeliveryLimit:
				problem = "Input should be less than or equal to " + strconv.Itoa(state.MaxDeliveryLimit)
			}
			if problem != "" {
				fail(w, 422, "validation_error", "Validation failed", map[string]string{"limit": problem})
				return
			}
			f.Limit = n
		}
		if db == nil {
			unavailable(w)
			return
		}
		history, err := db.ListNotificationDeliveries(r.Context(), f)
		switch {
		case errors.Is(err, state.ErrInvalidFilter):
			fail(w, 400, "validationerror", "Invalid delivery state or channel filter", nil)
		case err != nil:
			unavailable(w)
		default:
			write(w, 200, HistoryResponse{Snapshot: true, DeliveryHistory: history})
		}
	})
}

func unavailable(w http.ResponseWriter) {
	fail(w, 503, "internal", "Could not read notification history from this snapshot", nil)
}

func fail(w http.ResponseWriter, status int, code, detail string, fields map[string]string) {
	write(w, status, map[string]any{
		"error": code, "detail": detail, "hint": nil, "fields": fields,
		"output": nil, "coded": nil, "notes_coded": []string{},
	})
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
