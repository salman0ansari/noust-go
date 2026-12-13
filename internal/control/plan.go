// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package control

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const SchemaWindow = 1000

var (
	ErrRequest   = errors.New("invalid release activation request")
	ErrInventory = errors.New("inconsistent release inventory")
	ErrUnknown   = errors.New("release is not present")
	ErrNoCurrent = errors.New("no active release")
	ErrOldest    = errors.New("no earlier release")
	ErrUnserved  = errors.New("never-served release requires promotion")
)

// SchemaChange lists deployment IDs, oldest ID first, not secret-bearing
// database messages. The caller must explicitly approve going back past them.
type SchemaChange struct{ IDs []int64 }

func (*SchemaChange) Error() string { return "release crosses a database schema change" }

type ReleaseID string
type ReleaseStatus string
type Trigger string
type Operation string

const (
	// NoRow means no historical metadata, not a failed lookup. Older
	// installations had served directories before release rows existed.
	NoRow      ReleaseStatus = ""
	Built      ReleaseStatus = "built"
	Active     ReleaseStatus = "active"
	Superseded ReleaseStatus = "superseded"
	RolledBack ReleaseStatus = "rolled_back"
	Failed     ReleaseStatus = "failed"

	CLI     Trigger = "cli"
	Panel   Trigger = "panel"
	Webhook Trigger = "webhook"

	NoChange Operation = "unchanged"
	Activate Operation = "activate"
	Rollback Operation = "rollback"
)

// Inventory is one app's verified, locked snapshot. Current and Present
// come from the selection and its actual directories, not a history row.
// Deployments must be the latest SchemaWindow rows (or all if fewer),
// in store order: started_at DESC, id DESC. No successful-status filter.
type Inventory struct {
	Current     ReleaseID
	Present     map[ReleaseID]ReleaseStatus
	Deployments []Deployment
}

type Deployment struct {
	ID            int64
	Release       ReleaseID
	StartedAt     string
	SchemaChanged bool
}

type Request struct {
	Target          ReleaseID // Empty asks for the immediate predecessor, not the last successful row.
	Trigger         Trigger   // Empty defaults to CLI.
	SchemaConfirmed bool
}

type Plan struct {
	Target    ReleaseID
	Previous  ReleaseID
	Operation Operation
	Trigger   Trigger
	Legacy    bool
}

// Numeric suffixes are compared as decimal strings to avoid overflow.
// The stamp and commit occupy fixed-width ASCII fields. Validate the real
// instant too: e.g. 20260229 is not a release date.
var releaseName = regexp.MustCompile("^[0-9]{8}-[0-9]{6}-([a-f0-9]{7}|nogit)(-[1-9][0-9]*)?$")

func valid(id ReleaseID) bool {
	if len(id) > 255 || !releaseName.MatchString(string(id)) {
		return false
	}
	t, err := time.Parse("20060102-150405", string(id[:15]))
	return err == nil && t.Year() > 0
}

func sequence(id ReleaseID) string {
	_, suffix, ok := strings.Cut(string(id[16:]), "-")
	if !ok {
		return "1"
	}
	return suffix
}

// before is only called on validated IDs.
func before(a, b ReleaseID) bool {
	if a[:15] != b[:15] {
		return a[:15] < b[:15]
	}
	left, right := sequence(a), sequence(b)
	return cmp.Or(cmp.Compare(len(left), len(right)), cmp.Compare(left, right), cmp.Compare(a, b)) < 0
}

func validateRequest(q Request) error {
	if q.Target != "" && !valid(q.Target) {
		return ErrRequest
	}
	switch q.Trigger {
	case "", CLI, Panel, Webhook:
		return nil
	default:
		return ErrRequest
	}
}

// Decide implements the existing-release path, not staged promotion.
// It performs no execution, mutable state changes, or history writes.
func Decide(inv Inventory, q Request) (Plan, error) {
	if err := validateRequest(q); err != nil {
		return Plan{}, err
	}
	if q.Trigger == "" {
		q.Trigger = CLI
	}
	if inv.Current != "" {
		if _, ok := inv.Present[inv.Current]; !ok || !valid(inv.Current) {
			return Plan{}, ErrInventory
		}
	}
	if q.Target == "" && inv.Current == "" {
		return Plan{}, ErrNoCurrent
	}
	target := q.Target
	for id, status := range inv.Present {
		if !valid(id) {
			return Plan{}, ErrInventory
		}
		switch status {
		case NoRow, Built, Active, Superseded, RolledBack, Failed:
		default:
			return Plan{}, ErrInventory
		}
		if q.Target == "" && before(id, inv.Current) && (target == "" || before(target, id)) {
			target = id
		}
	}
	if target == "" {
		return Plan{}, ErrOldest
	}
	status, ok := inv.Present[target]
	if !ok {
		return Plan{}, ErrUnknown
	}
	p := Plan{Target: target, Previous: inv.Current, Operation: Activate, Trigger: q.Trigger, Legacy: status == NoRow}
	if target == inv.Current {
		p.Operation = NoChange
		return p, nil
	}
	if status == Built {
		return Plan{}, ErrUnserved
	}
	if inv.Current != "" && before(target, inv.Current) {
		p.Operation = Rollback
	}
	if !q.SchemaConfirmed {
		if err := checkSchema(inv.Deployments, p); err != nil {
			return Plan{}, err
		}
	}
	return p, nil
}

func checkSchema(rows []Deployment, p Plan) error {
	if len(rows) > SchemaWindow {
		return ErrInventory
	}
	seen := make(map[int64]struct{}, len(rows))
	var built int64
	for i, row := range rows {
		if row.ID <= 0 {
			return ErrInventory
		}
		if _, ok := seen[row.ID]; ok {
			return ErrInventory
		}
		seen[row.ID] = struct{}{}
		if i > 0 {
			prev := rows[i-1]
			if row.StartedAt > prev.StartedAt || (row.StartedAt == prev.StartedAt && row.ID > prev.ID) {
				return ErrInventory
			}
		}
		if row.Release == p.Target && built == 0 {
			built = row.ID
		}
	}
	// A target absent from the retained window can predate all its
	// recorded changes. Only moving forward can skip that conservative guard.
	if built == 0 && p.Operation != Rollback {
		return nil
	}
	var changed []int64
	for _, row := range rows {
		if row.SchemaChanged && row.ID > built {
			changed = append(changed, row.ID)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	return &SchemaChange{IDs: changed}
}
