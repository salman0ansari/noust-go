// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package panel

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

type sourceSnapshot struct {
	Snapshot bool `json:"snapshot"`
	Editable bool `json:"editable"`
	state.AppSourceOptions
}
type scheduleSnapshot struct {
	Snapshot bool `json:"snapshot"`
	Editable bool `json:"editable"`
	state.AppUpdateSchedule
}

// These two upstream forms make any successful response editable. Keep
// their ordinary requests unsupported; require an explicit opt-in from
// read-only consumers. Receipt history does not populate a settings form.
func (p *panel) appTrigger(w http.ResponseWriter, r *http.Request, raw, suffix string, q url.Values) {
	if suffix != "webhook/received" {
		opt, ok := q["snapshot"]
		if !ok {
			notFound(w)
			return
		}
		if len(opt) != 1 || opt[0] != "1" {
			fail(w, 400, "validation_error", "Use snapshot=1 once for the read-only view")
			return
		}
	}
	w.Header().Set("X-Noust-App-Trigger-Source", "snapshot")
	limit := state.DefaultWebhookReceipts
	if suffix == "webhook/received" && q.Has("limit") {
		var problem string
		limit, problem = receiptLimit(last(q, "limit"))
		if problem != "" {
			respond(w, 422, failure("validation_error", "Validation failed", map[string]string{"limit": problem}))
			return
		}
	}
	domain, err := state.NormalizeDomainOwner(raw)
	if err != nil {
		fail(w, 400, "domainerror", "Invalid domain")
		return
	}
	if !p.available(w) {
		return
	}
	var result any
	switch suffix {
	case "source-options":
		var options state.AppSourceOptions
		options, err = p.db.GetAppSourceOptions(r.Context(), domain)
		result = sourceSnapshot{Snapshot: true, AppSourceOptions: options}
	case "update-schedule":
		var schedule state.AppUpdateSchedule
		schedule, err = p.db.GetAppUpdateSchedule(r.Context(), domain)
		result = scheduleSnapshot{Snapshot: true, AppUpdateSchedule: schedule}
	case "webhook/received":
		result, err = p.db.ListWebhookReceipts(r.Context(), domain, limit)
	default:
		notFound(w)
		return
	}
	switch {
	case errors.Is(err, state.ErrNotFound):
		fail(w, 404, "not_found", "Application not found: "+domain)
	case err != nil:
		fail(w, 503, "internal", "Application trigger data unavailable in this snapshot")
	default:
		respond(w, 200, result)
	}
}

// Match the upstream integer input grammar for ordinary query values,
// including integral decimal strings. Keep overflow out of the SQL limit.
var receiptInteger = regexp.MustCompile(`^[+-]?[0-9](_?[0-9])*(\.0+)?$`)

func receiptLimit(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if !receiptInteger.MatchString(raw) {
		return 0, badInteger
	}
	digits, _, _ := strings.Cut(raw, ".")
	digits = strings.ReplaceAll(digits, "_", "")
	digits = strings.TrimLeft(strings.TrimPrefix(digits, "+"), "0")
	if digits == "" || strings.HasPrefix(digits, "-") {
		return 0, "Input should be greater than or equal to 1"
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n > state.MaxWebhookReceipts {
		return 0, "Input should be less than or equal to " + strconv.Itoa(state.MaxWebhookReceipts)
	}
	return n, ""
}
