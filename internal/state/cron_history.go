// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"time"
)

const (
	DefaultCronHistoryLimit = 100
	MaxCronHistoryLimit     = 500
	cronRetentionDays       = 30 // core/cron_once_history.py: KEEP_DAYS
)

// CronCompletion describes a retired one-time task, not a job definition.
// The numeric row ID is the only identifier. Missing times and exit status
// remain null; neither the outcome nor lateness is inferred from the clock.
type CronCompletion struct {
	ID         int64   `json:"id"`
	RunAt      string  `json:"run_at"`
	StartedAt  *string `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
	RetiredAt  string  `json:"retired_at"`
	Result     string  `json:"result"`
	ExitCode   *int    `json:"exit_code"`
	Late       bool    `json:"late"`
	OK         bool    `json:"ok"`
}

type CronHistory struct {
	Snapshot bool             `json:"snapshot"`
	Items    []CronCompletion `json:"items"`
	Total    int              `json:"total"` // All captured records, before limiting.
	Days     int              `json:"days"`  // Upstream retention policy, not the age of this snapshot.
}

// Do not accept computed columns (e.g. an expression relabelling task
// output as a result), even in an otherwise ordinary table.
const cronColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
    (name='id' AND type='INTEGER' AND pk=1) OR
    (name IN ('late','exit_code') AND type='INTEGER') OR
    (name IN ('run_at','started_at','finished_at','retired_at','result') AND type='TEXT')
)), count(*) FILTER (WHERE pk>0)
FROM pragma_table_xinfo('cron_once_history','main')`

// Check storage classes and byte lengths before sorting or copying cells
// into Go. The same immutable file supplies the count and page. No task
// names, commands, output, accounts, paths or service details are queried.
const cronCounts = `SELECT count(*), count(*) FILTER (WHERE
    typeof(id)='integer' AND id BETWEEN 1 AND 9007199254740991
    AND typeof(run_at)='text' AND octet_length(run_at)=25
    AND typeof(retired_at)='text' AND octet_length(retired_at)=25
    AND (started_at IS NULL OR (typeof(started_at)='text' AND octet_length(started_at)=25))
    AND (finished_at IS NULL OR (typeof(finished_at)='text' AND octet_length(finished_at)=25))
    AND (exit_code IS NULL OR (typeof(exit_code)='integer' AND exit_code BETWEEN 0 AND 255))
    AND typeof(late)='integer' AND late IN (0,1)
    AND typeof(result)='text' AND octet_length(result)<=15
    AND result COLLATE BINARY IN ('success','exit-code','timeout','signal','core-dump',
        'watchdog','resources','start-limit-hit','protocol','oom-kill','exec-condition','unknown')
) FROM main.cron_once_history`

// Like CronOnceHistory.recent, sort by the stored local timestamp text
// (not its UTC conversion) and break ties with the newest record ID.
const cronRows = `SELECT id,run_at,started_at,finished_at,retired_at,result,exit_code,late
FROM main.cron_once_history ORDER BY run_at COLLATE BINARY DESC,id DESC LIMIT ?`

// ListCronHistory returns the captured records without running Python's
// destructive 30-day pruning or consulting the viewer's clock or time zone.
// A missing ledger is not a valid empty history.
func (s *Store) ListCronHistory(ctx context.Context, limit int) (CronHistory, error) {
	if limit == 0 {
		limit = DefaultCronHistoryLimit
	}
	if limit < 1 || limit > MaxCronHistoryLimit {
		return CronHistory{}, ErrInvalidFilter
	}
	present, err := s.optionalTable(ctx, "cron_once_history")
	if err != nil {
		return CronHistory{}, err
	}
	if !present {
		return CronHistory{}, ErrSchema
	}
	var columns, keys int
	if err := s.db.QueryRowContext(ctx, cronColumns).Scan(&columns, &keys); err != nil {
		return CronHistory{}, readError(ctx, err)
	}
	if columns != 8 || keys != 1 {
		return CronHistory{}, ErrSchema
	}
	var total, valid int
	if err := s.db.QueryRowContext(ctx, cronCounts).Scan(&total, &valid); err != nil {
		return CronHistory{}, readError(ctx, err)
	}
	if valid != total {
		return CronHistory{}, ErrRead
	}
	rows, err := s.db.QueryContext(ctx, cronRows, limit)
	if err != nil {
		return CronHistory{}, readError(ctx, err)
	}
	defer rows.Close()
	items := make([]CronCompletion, 0, min(limit, total))
	for rows.Next() {
		var c CronCompletion
		err := rows.Scan(&c.ID, &c.RunAt, &c.StartedAt, &c.FinishedAt, &c.RetiredAt, &c.Result, &c.ExitCode, &c.Late)
		if err != nil {
			return CronHistory{}, readError(ctx, err)
		}
		if !validCronTime(c.RunAt, false) || !validCronTime(c.RetiredAt, true) ||
			(c.StartedAt != nil && !validCronTime(*c.StartedAt, true)) ||
			(c.FinishedAt != nil && !validCronTime(*c.FinishedAt, true)) {
			return CronHistory{}, ErrRead
		}
		c.OK = c.Result == "success"
		items = append(items, c)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return CronHistory{}, err
	}
	return CronHistory{Snapshot: true, Items: items, Total: total, Days: cronRetentionDays}, nil
}

// The v18 writer uses datetime.isoformat(timespec="seconds") with an
// explicit offset. Reject normalized offsets like +01:60 and year zero.
func validCronTime(value string, utc bool) bool {
	const layout = "2006-01-02T15:04:05-07:00"
	t, err := time.ParseInLocation(layout, value, time.UTC)
	if err != nil || t.Year() == 0 {
		return false
	}
	_, offset := t.Zone()
	return (!utc || offset == 0) && offset > -86400 && offset < 86400 && t.Format(layout) == value
}
