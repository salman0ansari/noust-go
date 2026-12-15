// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package freezeschedule evaluates detached deploy-freeze metadata. It
// does not load a database, authorize a deployment, or change a schedule.
package freezeschedule

import (
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxRows = 16_384

var (
	ErrInput    = errors.New("invalid freeze decision input")
	ErrSnapshot = errors.New("invalid detached freeze snapshot")
)

type State string

const (
	Active    State = "active"
	Scheduled State = "scheduled"
	Ended     State = "ended"
	Lifted    State = "lifted"
)

// Row projects only the columns needed for deciding. Nil Domain denotes
// server scope. Nil EndsAt denotes no scheduled end, not an unknown time.
type Row struct {
	ID       int64      `json:"id"`
	Domain   *string    `json:"domain"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
	LiftedAt *time.Time `json:"lifted_at"`
}

// Decision is an observation, not a permit or a mutation plan. States are
// indexed by the input rows; VisibleIDs and AllIDs are in descending ID order.
type Decision struct {
	States     []State `json:"states"`
	VisibleIDs []int64 `json:"visible_ids"`
	AllIDs     []int64 `json:"all_ids"`
	ActiveID   *int64  `json:"active_id"`
}

var forever = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)

func validClock(t time.Time) bool {
	u := t.UTC()
	return u.Year() >= 1 && u.Year() <= 9999 && u.Nanosecond()%1000 == 0
}

func validScope(s string) bool {
	return len(s) > 0 && len(s) <= 253 && utf8.ValidString(s) &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

func stateAt(r Row, now time.Time) State {
	switch {
	case r.LiftedAt != nil:
		return Lifted
	case r.StartsAt.UTC().After(now):
		return Scheduled
	case r.EndsAt != nil && !r.EndsAt.UTC().After(now):
		return Ended
	default:
		return Active
	}
}

func lastEnd(r Row) time.Time {
	if r.EndsAt == nil {
		return forever
	}
	return r.EndsAt.UTC()
}

func outranks(candidate, held Row) bool {
	a, b := lastEnd(candidate), lastEnd(held)
	if !a.Equal(b) {
		return a.After(b)
	}
	if (candidate.Domain != nil) != (held.Domain != nil) {
		return candidate.Domain != nil
	}
	return candidate.ID > held.ID
}

// Evaluate mirrors Freeze.state, list_freezes and active_for for one
// explicitly provided clock and a complete detached snapshot. Callers are
// responsible for supplying all rows. An empty, non-nil slice declares that
// there are none. Invalid or duplicate rows never return a partial decision.
func Evaluate(rows []Row, domain string, now time.Time) (Decision, error) {
	if !validScope(domain) || !validClock(now) {
		return Decision{}, ErrInput
	}
	if rows == nil || len(rows) > MaxRows {
		return Decision{}, ErrSnapshot
	}
	now = now.UTC()
	out := Decision{States: make([]State, len(rows)), VisibleIDs: make([]int64, 0, len(rows)),
		AllIDs: make([]int64, 0, len(rows))}
	seen := make(map[int64]struct{}, len(rows))
	best := -1
	for i, r := range rows {
		_, repeated := seen[r.ID]
		if r.ID <= 0 || repeated || r.Domain != nil && !validScope(*r.Domain) || !validClock(r.StartsAt) ||
			r.EndsAt != nil && (!validClock(*r.EndsAt) || r.EndsAt.UTC().Before(r.StartsAt.UTC())) ||
			r.LiftedAt != nil && !validClock(*r.LiftedAt) {
			return Decision{}, ErrSnapshot
		}
		seen[r.ID] = struct{}{}
		s := stateAt(r, now)
		out.States[i] = s
		out.AllIDs = append(out.AllIDs, r.ID)
		if s == Active || s == Scheduled {
			out.VisibleIDs = append(out.VisibleIDs, r.ID)
		}
		if s == Active && (r.Domain == nil || *r.Domain == domain) && (best < 0 || outranks(r, rows[best])) {
			best = i
		}
	}
	sort.Slice(out.AllIDs, func(i, j int) bool { return out.AllIDs[i] > out.AllIDs[j] })
	sort.Slice(out.VisibleIDs, func(i, j int) bool { return out.VisibleIDs[i] > out.VisibleIDs[j] })
	if best >= 0 {
		id := rows[best].ID
		out.ActiveID = &id
	}
	return out, nil
}
