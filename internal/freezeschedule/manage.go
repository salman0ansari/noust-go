// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package freezeschedule

import (
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxReason = 300 // Python characters, not UTF-8 bytes
	MaxDays   = 90
)

var (
	ErrChange     = errors.New("expected exactly one freeze management operation")
	ErrUnknownApp = errors.New("application not found in the supplied freeze catalog")
	ErrCapacity   = errors.New("freeze history has no remaining identifiers or space")
	ErrReplace    = errors.New("replacement requires an active or scheduled row and its exact scope")
)

// FieldError identifies a refused input without repeating the supplied reason
// or application. At this layer time arguments are typed, not local strings.
type FieldError struct{ Field string }

func (e *FieldError) Error() string { return "invalid freeze " + e.Field }

// Freeze is the durable metadata retained by the pinned management model.
// Row contains the smaller projection needed to decide a deployment gate.
type Freeze struct {
	Row
	Reason    string    `json:"reason"`
	CreatedBy *string   `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	LiftedBy  *string   `json:"lifted_by"`
}

// Calendar is a complete detached catalog and history. A nil slice is not an
// assertion that the inventory is empty. LastID is the monotonic high-water
// identifier; gaps are allowed, and lifts never reuse a number.
type Calendar struct {
	Apps   []string `json:"apps"`
	LastID int64    `json:"last_id"`
	Rows   []Freeze `json:"rows"`
}

type Creation struct {
	Reason   string     `json:"reason"`
	Domain   *string    `json:"domain"` // nil means server scope
	StartsAt *time.Time `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
	Hours    *float64   `json:"hours"`
	By       *string    `json:"by"`
}

type LiftRequest struct {
	ID     *int64  `json:"id"` // when present takes precedence over Domain, as in Python core
	Domain *string `json:"domain"`
	By     *string `json:"by"`
}

// Replacement is a Go fixture composition of Lift + Create, not a pinned
// Python method. Preserve the original row and scope, and assign a new ID.
type Replacement struct {
	ID  int64    `json:"id"`
	New Creation `json:"new"`
}

type Change struct {
	Create  *Creation    `json:"create,omitempty"`
	Lift    *LiftRequest `json:"lift,omitempty"`
	Replace *Replacement `json:"replace,omitempty"`
}

// Plan reports the next detached calendar, not a commit. Lifted contains
// pre-lift records, newest first, like Python's lift return value. The
// calendar contains their updated state and retained metadata.
type Plan struct {
	Calendar Calendar
	Created  *Freeze
	Lifted   []Freeze
}

func (p Plan) Changed() bool { return p.Created != nil || len(p.Lifted) > 0 }

func pythonSpace(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
}

func normalizedReason(s string) string { return strings.TrimFunc(s, pythonSpace) }

func properReason(r string) bool {
	return r != "" && utf8.ValidString(r) && utf8.RuneCountInString(r) <= MaxReason
}

func actorOK(p *string) bool { return p == nil || utf8.ValidString(*p) }

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneRow(r Row) Row {
	r.Domain, r.EndsAt, r.LiftedAt = clonePtr(r.Domain), clonePtr(r.EndsAt), clonePtr(r.LiftedAt)
	return r
}

func cloneFreeze(f Freeze) Freeze {
	f.Row = cloneRow(f.Row)
	f.CreatedBy, f.LiftedBy = clonePtr(f.CreatedBy), clonePtr(f.LiftedBy)
	return f
}

func (c Calendar) copy() Calendar {
	out := Calendar{Apps: append(make([]string, 0, len(c.Apps)), c.Apps...), LastID: c.LastID, Rows: make([]Freeze, len(c.Rows))}
	for i, f := range c.Rows {
		out.Rows[i] = cloneFreeze(f)
	}
	return out
}

// GateRows returns a detached projection. Validate before consuming a
// calendar from a storage boundary; no returned pointers alias the input.
func (c Calendar) GateRows() []Row {
	if c.Rows == nil {
		return nil
	}
	rows := make([]Row, len(c.Rows))
	for i, f := range c.Rows {
		rows[i] = cloneRow(f.Row)
	}
	return rows
}

func (c Calendar) hasApp(domain string) bool {
	for _, a := range c.Apps {
		if a == domain {
			return true
		}
	}
	return false
}

func second(t time.Time) bool { return validClock(t) && t.Nanosecond() == 0 }

// Validate rejects incomplete or contradictory history. Equal stored bounds
// can arise when Python validates a short positive interval before storing
// both times at second precision.
func (c Calendar) Validate() error {
	if c.LastID < 0 || c.Apps == nil || c.Rows == nil || len(c.Apps) > MaxRows || len(c.Rows) > MaxRows {
		return ErrSnapshot
	}
	apps := make(map[string]bool, len(c.Apps))
	for _, d := range c.Apps {
		if !validScope(d) || apps[d] {
			return ErrSnapshot
		}
		apps[d] = true
	}
	ids := make(map[int64]bool, len(c.Rows))
	for _, f := range c.Rows {
		if f.ID <= 0 || f.ID > c.LastID || ids[f.ID] ||
			f.Domain != nil && !apps[*f.Domain] ||
			!properReason(f.Reason) || f.Reason != normalizedReason(f.Reason) ||
			!actorOK(f.CreatedBy) || !actorOK(f.LiftedBy) || !second(f.CreatedAt) ||
			!second(f.StartsAt) || f.EndsAt != nil && (!second(*f.EndsAt) || f.EndsAt.Before(f.StartsAt) ||
			f.EndsAt.Sub(f.StartsAt) > MaxDays*24*time.Hour) ||
			f.LiftedAt != nil && !second(*f.LiftedAt) || f.LiftedAt == nil && f.LiftedBy != nil {
			return ErrSnapshot
		}
		ids[f.ID] = true
	}
	return nil
}

// View applies the pinned visibility, history and tie-break rules to the
// complete normalized calendar. It does not authorize access to the rows.
func (c Calendar) View(domain string, now time.Time) (Decision, error) {
	if err := c.Validate(); err != nil {
		return Decision{}, err
	}
	return Evaluate(c.GateRows(), domain, now)
}

// PlanChange evaluates complete detached metadata with one injected clock.
// In Python create reads the clock twice; the reference fixture pins both
// readings to this same instant. Never treat this plan as a durable result.
func (c Calendar) PlanChange(req Change, now time.Time) (Plan, error) {
	if !validClock(now) {
		return Plan{}, ErrInput
	}
	if err := c.Validate(); err != nil {
		return Plan{}, err
	}
	out := Plan{Calendar: c.copy(), Lifted: []Freeze{}}
	switch {
	case req.Create != nil && req.Lift == nil && req.Replace == nil:
		f, err := c.propose(*req.Create, now)
		if err != nil {
			return Plan{}, err
		}
		out.add(f)
	case req.Lift != nil && req.Create == nil && req.Replace == nil:
		if !actorOK(req.Lift.By) {
			return Plan{}, &FieldError{Field: "by"}
		}
		out.lift(*req.Lift, now)
	case req.Replace != nil && req.Create == nil && req.Lift == nil:
		r := req.Replace
		ok := false
		for _, f := range c.Rows {
			if f.ID == r.ID && visible(f.Row, now) && sameScope(f.Domain, r.New.Domain) {
				ok = true
				break
			}
		}
		if !ok {
			return Plan{}, ErrReplace
		}
		// Validate and allocate before touching the old record. The caller
		// later commits the whole amended calendar, never separate edits.
		f, err := c.propose(r.New, now)
		if err != nil {
			return Plan{}, err
		}
		out.lift(LiftRequest{ID: &r.ID, By: r.New.By}, now)
		out.add(f)
	default:
		return Plan{}, ErrChange
	}
	return out, nil
}

func (c Calendar) propose(in Creation, now time.Time) (Freeze, error) {
	text := normalizedReason(in.Reason)
	if !properReason(text) {
		return Freeze{}, &FieldError{Field: "reason"}
	}
	if in.EndsAt != nil && in.Hours != nil {
		return Freeze{}, &FieldError{Field: "ends_at"}
	}
	start := now
	if in.StartsAt != nil {
		start = *in.StartsAt
	}
	if !validClock(start) {
		return Freeze{}, &FieldError{Field: "starts_at"}
	}
	start = start.UTC()
	var ends *time.Time
	switch {
	case in.EndsAt != nil:
		ends = clonePtr(in.EndsAt)
	case in.Hours != nil:
		h := *in.Hours
		if h <= 0 || math.IsNaN(h) || math.IsInf(h, 0) {
			return Freeze{}, &FieldError{Field: "hours"}
		}
		whole, frac := math.Modf(h)
		if whole > MaxDays*24 {
			return Freeze{}, &FieldError{Field: "ends_at"}
		}
		const hourMicros = int64(time.Hour / time.Microsecond)
		// datetime.timedelta rounds the fractional contribution to the
		// nearest microsecond, ties to even; one whole hour is even.
		micros := int64(whole)*hourMicros + int64(math.RoundToEven(frac*float64(hourMicros)))
		end := start.Add(time.Duration(micros) * time.Microsecond)
		ends = &end
	}
	if ends != nil {
		if !validClock(*ends) || !ends.After(start) || ends.Sub(start) > MaxDays*24*time.Hour {
			return Freeze{}, &FieldError{Field: "ends_at"}
		}
		stored := ends.UTC().Truncate(time.Second)
		ends = &stored
	}
	if in.Domain != nil && !c.hasApp(*in.Domain) {
		return Freeze{}, ErrUnknownApp
	}
	if !actorOK(in.By) {
		return Freeze{}, &FieldError{Field: "by"}
	}
	if c.LastID == math.MaxInt64 || len(c.Rows) >= MaxRows {
		return Freeze{}, ErrCapacity
	}
	return Freeze{
		Row:    Row{ID: c.LastID + 1, Domain: clonePtr(in.Domain), StartsAt: start.Truncate(time.Second), EndsAt: ends},
		Reason: text, CreatedAt: now.UTC().Truncate(time.Second), CreatedBy: clonePtr(in.By),
	}, nil
}

func (p *Plan) add(f Freeze) {
	p.Calendar.Rows = append(p.Calendar.Rows, f)
	p.Calendar.LastID = f.ID
	display := cloneFreeze(f)
	p.Created = &display
}

func sameScope(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func visible(row Row, now time.Time) bool {
	state := stateAt(row, now)
	return state == Active || state == Scheduled
}

func (p *Plan) lift(r LiftRequest, now time.Time) {
	for i := range p.Calendar.Rows {
		f := &p.Calendar.Rows[i]
		match := r.ID == nil && sameScope(f.Domain, r.Domain) || r.ID != nil && f.ID == *r.ID
		if visible(f.Row, now) && match {
			p.Lifted = append(p.Lifted, cloneFreeze(*f))
			at := now.UTC().Truncate(time.Second)
			f.LiftedAt, f.LiftedBy = &at, clonePtr(r.By)
		}
	}
	sort.Slice(p.Lifted, func(i, j int) bool { return p.Lifted[i].ID > p.Lifted[j].ID })
}
