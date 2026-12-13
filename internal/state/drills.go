// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"time"
)

const (
	DefaultDrillLimit = 10 // cli/commands/backup_drill.py: drills_command
	MaxDrillLimit     = 100
	maxDomainDrills   = 2048
)

// RecordedDrill describes one historic domain record, never an actual
// restore. RecordedOK is the stored integer flag, not a new verdict based
// on the private steps in the report.
type RecordedDrill struct {
	ID              int64   `json:"id"`
	Domain          string  `json:"domain"`
	Trigger         string  `json:"trigger"`
	RecordedOK      bool    `json:"recorded_ok"`
	StartedAt       string  `json:"started_at"`
	FinishedAt      string  `json:"finished_at"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// DrillHistory is keyed by domain, not by application or tenant. LastOKID
// and LastOKAt refer to the highest ID with saved ok=1 before pagination.
// Both are nil if the snapshot contains no such row.
type DrillHistory struct {
	Domain   string          `json:"domain"`
	Items    []RecordedDrill `json:"items"`
	LastOKID *int64          `json:"last_ok_id"`
	LastOKAt *string         `json:"last_ok_at"`
}

const drillColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
    (name='id' AND type='INTEGER' AND pk=1)
    OR (name='ok' AND type='INTEGER')
    OR (name IN ('app_domain','trigger','started_at','finished_at') AND type='TEXT')
))=6 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`

// Match DrillRecords.list's exact domain and descending numeric ID, using
// the v18 (app_domain, id DESC) index. Only bounded, ordinary columns cross
// into Go. Neither the serialized report nor the backup name is selected.
const drillRows = `SELECT
    CASE WHEN typeof(id)='integer' AND id BETWEEN 1 AND 9007199254740991
        AND typeof(app_domain)='text' THEN id END,
    CASE WHEN typeof("trigger")='text' AND octet_length("trigger")<=8
        AND "trigger" COLLATE BINARY IN ('manual','schedule') THEN "trigger" END,
    CASE WHEN typeof(ok)='integer' AND ok IN (0,1) THEN ok END,
    CASE WHEN typeof(started_at)='text' AND octet_length(started_at)=25 THEN started_at END,
    CASE WHEN typeof(finished_at)='text' AND octet_length(finished_at)=25 THEN finished_at END
FROM main.restore_drills WHERE app_domain COLLATE BINARY=? ORDER BY id DESC LIMIT ?`

// RestoreDrill.run writes utc_now_iso("seconds"), including an explicit
// +00:00. Never attach the viewer's timezone to an ambiguous timestamp.
func drillTime(stamp string) (int64, bool) {
	const layout = "2006-01-02T15:04:05+00:00"
	t, err := time.Parse(layout, stamp)
	return t.Unix(), err == nil && t.Year() > 0 && t.Format(layout) == stamp
}

// ListRecordedDrills requires operator authority over the entire closed
// copy. Check captured placement for one explicit application, but do not
// attribute prior domain use to that application. restore_drills contains
// no app ID, and apps.created_at is written in unspecified local time.
func (s *Store) ListRecordedDrills(ctx context.Context, raw string, limit int) (DrillHistory, error) {
	domain, err := NormalizeDomainOwner(raw)
	if err != nil || limit < 1 || limit > MaxDrillLimit {
		return DrillHistory{}, ErrInvalidFilter
	}
	var valid bool
	if err := s.db.QueryRowContext(ctx, runsOwnerColumns).Scan(&valid); err != nil {
		return DrillHistory{}, readError(ctx, err)
	}
	if !valid {
		return DrillHistory{}, ErrSchema
	}
	var count int
	var appID int64
	if err := s.db.QueryRowContext(ctx, serviceOwner, domain).Scan(&count, &appID); err != nil {
		return DrillHistory{}, readError(ctx, err)
	}
	if count == 0 {
		return DrillHistory{}, ErrNotFound
	}
	if count != 1 || appID <= 0 {
		return DrillHistory{}, ErrRead
	}
	if err := s.triggerColumns(ctx, "restore_drills", drillColumns); err != nil {
		return DrillHistory{}, err
	}
	rows, err := s.db.QueryContext(ctx, drillRows, domain, maxDomainDrills+1)
	if err != nil {
		return DrillHistory{}, readError(ctx, err)
	}
	defer rows.Close()
	result := DrillHistory{Domain: domain, Items: []RecordedDrill{}}
	n := 0
	for rows.Next() {
		n++
		if n > maxDomainDrills {
			return DrillHistory{}, ErrRead
		}
		d := RecordedDrill{Domain: domain}
		if err := rows.Scan(&d.ID, &d.Trigger, &d.RecordedOK, &d.StartedAt, &d.FinishedAt); err != nil {
			return DrillHistory{}, readError(ctx, err)
		}
		start, startOK := drillTime(d.StartedAt)
		end, endOK := drillTime(d.FinishedAt)
		if !startOK || !endOK {
			return DrillHistory{}, ErrRead
		}
		// DrillReport.duration_seconds clamps a backwards clock to zero.
		d.DurationSeconds = float64(max(end-start, 0))
		if result.LastOKID == nil && d.RecordedOK {
			id, at := d.ID, d.FinishedAt
			result.LastOKID, result.LastOKAt = &id, &at
		}
		if len(result.Items) < limit {
			result.Items = append(result.Items, d)
		}
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return DrillHistory{}, err
	}
	return result, nil
}
