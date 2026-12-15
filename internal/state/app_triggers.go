// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"errors"
	"regexp"
	"time"
)

// These two views are not drafts to round-trip through a settings editor.
// A nil WatchPaths means patterns are withheld, never "watch all files".
// Only their count leaves SQLite. No remote, refs, author or credentials.
type AppSourceOptions struct {
	Domain         string   `json:"domain"`
	Submodules     bool     `json:"submodules"`
	LFS            string   `json:"lfs"`
	Shallow        bool     `json:"shallow"`
	WatchPaths     []string `json:"watch_paths"`
	WatchPathCount int      `json:"watch_path_count"`
	SkipMarkers    bool     `json:"skip_markers"`
	Customised     bool     `json:"customised"`
}

// Enabled is stored intent, never timer liveness. NextRun and LastDetail
// are always null. A saved but unrecognized calendar is withheld.
type AppUpdateSchedule struct {
	Domain           string            `json:"domain"`
	Scheduled        bool              `json:"scheduled"`
	Calendar         *string           `json:"calendar"`
	Enabled          bool              `json:"enabled"`
	BackupFirst      bool              `json:"backup_first"`
	OnlyIfNew        bool              `json:"only_if_new"`
	NextRun          *string           `json:"next_run"`
	LastRunAt        *string           `json:"last_run_at"`
	LastOutcome      *string           `json:"last_outcome"`
	LastDetail       *string           `json:"last_detail"`
	LastDeploymentID *int64            `json:"last_deployment_id"`
	Aliases          map[string]string `json:"aliases"`
}

const (
	DefaultWebhookReceipts = 50
	MaxWebhookReceipts     = 100
)

// WebhookReceipt is a recorded inbound event, not a deployment attempt.
// Free text and external identifiers are never selected. A folded refusal
// is one row; Count is the number of events that row represents.
type WebhookReceipt struct {
	ID         int64   `json:"id"`
	ReceivedAt string  `json:"received_at"`
	Provider   *string `json:"provider"`
	Event      *string `json:"event"`
	Outcome    string  `json:"outcome"`
	Branch     *string `json:"branch"`
	Detail     *string `json:"detail"`
	JobID      *string `json:"job_id"`
	DeliveryID *string `json:"delivery_id"`
	Count      int64   `json:"count"`
}

type WebhookReceipts struct {
	Domain string           `json:"domain"`
	Items  []WebhookReceipt `json:"items"`
	Total  int              `json:"total"`
}

// Require real stored columns with a single integer primary key. The
// optional v18 tables may be absent in smaller inventory-only snapshots;
// absence must not be interpreted as default settings or empty history.
// Keep all schema inspection in SQLite, including for wide apps tables.
// Only these fixed queries and table names are passed to triggerColumns.
const (
	triggerOwnerColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='id' AND type='INTEGER' AND pk=1) OR (name='domain' AND type='TEXT')
    ))=2 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`
	sourceColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='app_id' AND type='INTEGER' AND pk=1)
        OR (name IN ('submodules','shallow','skip_markers') AND type='INTEGER')
        OR (name IN ('lfs','watch_paths') AND type='TEXT')
    ))=6 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`
	scheduleColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='app_id' AND type='INTEGER' AND pk=1)
        OR (name IN ('enabled','backup_first','only_if_new','last_deployment_id') AND type='INTEGER')
        OR (name IN ('calendar','last_run_at','last_outcome') AND type='TEXT')
    ))=8 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`
	receiptColumns = `SELECT count(*) FILTER (WHERE hidden=0 AND (
        (name='id' AND type='INTEGER' AND pk=1)
        OR (name IN ('app_id','count') AND type='INTEGER')
        OR (name IN ('received_at','provider','event','outcome') AND type='TEXT')
    ))=7 AND count(*) FILTER (WHERE pk>0)=1 FROM pragma_table_xinfo(?,'main')`
)

func (s *Store) triggerColumns(ctx context.Context, table, shape string) error {
	present, err := s.optionalTable(ctx, table)
	if err != nil {
		return err
	}
	if !present {
		return ErrSchema
	}
	var ok bool
	if err := s.db.QueryRowContext(ctx, shape, table).Scan(&ok); err != nil {
		return readError(ctx, err)
	}
	if !ok {
		return ErrSchema
	}
	return nil
}

// Each trigger table is joined by the application's numeric id. Lookup
// happens first, before loading any optional table, as known_app does.
func (s *Store) triggerOwner(ctx context.Context, domain string) (string, int64, error) {
	key, err := NormalizeDomainOwner(domain)
	if err != nil {
		return "", 0, err
	}
	if err := s.triggerColumns(ctx, "apps", triggerOwnerColumns); err != nil {
		return "", 0, err
	}
	const query = `SELECT count(*),coalesce(min(id),0) FROM main.apps WHERE domain COLLATE BINARY=?`
	var n int
	var id int64
	if err := s.db.QueryRowContext(ctx, query, key).Scan(&n, &id); err != nil {
		return "", 0, readError(ctx, err)
	}
	if n == 0 {
		return "", 0, ErrNotFound
	}
	if n != 1 || id < 1 {
		return "", 0, ErrRead
	}
	return key, id, nil
}

// Validate at most 100 upstream patterns of 300 characters plus an
// optional negation. Bound the encoded JSON before invoking json_each.
// Do not copy strings, even to the Go process, merely to count them.
const sourceOptionsRow = `SELECT
    CASE WHEN typeof(submodules)='integer' AND submodules IN (0,1)
        AND typeof(shallow)='integer' AND shallow IN (0,1)
        AND typeof(skip_markers)='integer' AND skip_markers IN (0,1)
        THEN submodules END,
    CASE WHEN typeof(lfs)='text' AND lfs COLLATE BINARY IN ('auto','on','off') THEN lfs END,
    CASE WHEN typeof(shallow)='integer' THEN shallow END,
    CASE WHEN typeof(skip_markers)='integer' THEN skip_markers END,
    CASE WHEN typeof(watch_paths)='text' AND octet_length(watch_paths) BETWEEN 2 AND 370000 THEN
        CASE WHEN json_valid(watch_paths) AND json_type(watch_paths)='array'
            AND json_array_length(watch_paths)<=100
            AND NOT EXISTS (SELECT 1 FROM json_each(watch_paths) WHERE type<>'text'
                OR instr(value,char(0))>0 OR value='!'
                OR length(value) NOT BETWEEN 1 AND 300+(substr(value,1,1)='!'))
            THEN json_array_length(watch_paths) END END
FROM main.app_source WHERE app_id=?`

func (s *Store) GetAppSourceOptions(ctx context.Context, domain string) (AppSourceOptions, error) {
	key, id, err := s.triggerOwner(ctx, domain)
	if err != nil {
		return AppSourceOptions{}, err
	}
	if err := s.triggerColumns(ctx, "app_source", sourceColumns); err != nil {
		return AppSourceOptions{}, err
	}
	var row AppSourceOptions
	err = s.db.QueryRowContext(ctx, sourceOptionsRow, id).Scan(&row.Submodules, &row.LFS, &row.Shallow, &row.SkipMarkers, &row.WatchPathCount)
	if err = readError(ctx, err); errors.Is(err, ErrNotFound) {
		// core/app_source_store.py: no row in a present table means defaults.
		return AppSourceOptions{Domain: key, Submodules: true, LFS: "auto", Shallow: true, WatchPaths: []string{}, SkipMarkers: true}, nil
	} else if err != nil {
		return AppSourceOptions{}, err
	}
	row.Domain, row.Customised = key, true
	if row.WatchPathCount == 0 {
		row.WatchPaths = []string{}
	}
	return row, nil
}

// Allow only date/time fields, weekday ranges and optional UTC. This is
// intentionally narrower than systemd syntax: never relay arbitrary text,
// resolve a timer, inspect a service or interpret expressions here.
const (
	calendarDay  = `(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)`
	calendarUnit = `(?:\*|[0-9]{1,2}(?:\.\.[0-9]{1,2})?)(?:/[0-9]{1,2})?`
	calendarList = calendarUnit + `(?:,` + calendarUnit + `)*`
)

var recordedCalendar = regexp.MustCompile(`^(?:` + calendarDay + `(?:(?:,|\.\.)` + calendarDay + `)* )?` +
	`(?:(?:\*|[0-9]{4})-` + calendarList + `-` + calendarList + ` )?` +
	calendarList + `:` + calendarList + `(?::` + calendarList + `)?(?: UTC)?$`)
var triggerStamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])?$`)

func validTriggerTime(value string, allowLocal bool) bool {
	if !triggerStamp.MatchString(value) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil && allowLocal {
		t, err = time.Parse("2006-01-02T15:04:05", value)
	}
	return err == nil && t.Year() > 0
}

// No created_by or last_detail. Link a deployment only if the snapshot
// actually records it for this application, not a stale or cross-app id.
const scheduleRow = `SELECT
    CASE WHEN typeof(calendar)='text' AND octet_length(calendar) BETWEEN 1 AND 128
        AND typeof(enabled)='integer' AND enabled IN (0,1)
        AND typeof(backup_first)='integer' AND backup_first IN (0,1)
        AND typeof(only_if_new)='integer' AND only_if_new IN (0,1)
        AND (last_run_at IS NULL OR (typeof(last_run_at)='text' AND octet_length(last_run_at)<=32))
        AND (last_outcome IS NULL OR last_outcome COLLATE BINARY IN ('updated','nothing_new','held','backup_failed','failed'))
        AND (last_deployment_id IS NULL OR (typeof(last_deployment_id)='integer'
            AND last_deployment_id BETWEEN 1 AND 9007199254740991))
        THEN calendar END,
    CASE WHEN typeof(enabled)='integer' THEN enabled END,
    CASE WHEN typeof(backup_first)='integer' THEN backup_first END,
    CASE WHEN typeof(only_if_new)='integer' THEN only_if_new END,
    CASE WHEN octet_length(last_run_at)<=32 THEN last_run_at END,
    CASE WHEN octet_length(last_outcome)<=13 THEN last_outcome END,
    CASE WHEN EXISTS (SELECT 1 FROM main.deployments d WHERE d.id=u.last_deployment_id
        AND d.domain COLLATE BINARY=?) THEN last_deployment_id END
FROM main.update_schedules u WHERE app_id=?`

func (s *Store) GetAppUpdateSchedule(ctx context.Context, domain string) (AppUpdateSchedule, error) {
	key, id, err := s.triggerOwner(ctx, domain)
	if err != nil {
		return AppUpdateSchedule{}, err
	}
	if err := s.triggerColumns(ctx, "update_schedules", scheduleColumns); err != nil {
		return AppUpdateSchedule{}, err
	}
	if err := s.triggerColumns(ctx, "deployments", triggerOwnerColumns); err != nil {
		return AppUpdateSchedule{}, err
	}
	row := AppUpdateSchedule{Domain: key, Enabled: true, BackupFirst: true, OnlyIfNew: true,
		Aliases: map[string]string{"hourly": "*-*-* *:00:00", "daily": "*-*-* 03:00:00", "weekly": "Sun *-*-* 03:00:00", "monthly": "*-*-01 03:00:00"}}
	var cal string
	err = s.db.QueryRowContext(ctx, scheduleRow, key, id).Scan(&cal, &row.Enabled, &row.BackupFirst, &row.OnlyIfNew, &row.LastRunAt, &row.LastOutcome, &row.LastDeploymentID)
	if err = readError(ctx, err); errors.Is(err, ErrNotFound) {
		return row, nil
	} else if err != nil {
		return AppUpdateSchedule{}, err
	}
	if row.LastRunAt != nil && !validTriggerTime(*row.LastRunAt, false) {
		return AppUpdateSchedule{}, ErrRead
	}
	row.Scheduled = true
	if recordedCalendar.MatchString(cal) {
		row.Calendar = &cal
	}
	return row, nil
}

// The event fields are allow-listed because even an unverified sender may
// influence what is recorded. Unknown provider/event values become null.
// Limit is applied after owner filtering. No URL, secret, delivery id, job
// identifier, branch, message or other externally supplied payload is read.
const receiptRows = `SELECT
    CASE WHEN id BETWEEN 1 AND 9007199254740991 AND typeof(app_id)='integer'
        AND typeof(received_at)='text' AND octet_length(received_at) BETWEEN 19 AND 32
        AND typeof(count)='integer' AND count BETWEEN 1 AND 9007199254740991
        AND outcome COLLATE BINARY IN ('deploy_started','preview_started','ping','ignored_branch',
            'ignored_tag','ignored_event','ignored_pull_request','ignored_skip','ignored_paths',
            'ignored_paused','ignored_frozen','duplicate','bad_signature','locked','queue_full')
        THEN id END, CASE WHEN octet_length(received_at)<=32 THEN received_at END,
    CASE WHEN provider COLLATE BINARY IN ('github','github-app','gitlab','gitea','forgejo','gogs','bitbucket')
        THEN provider END,
    CASE WHEN event COLLATE BINARY IN ('push','ping','pull_request','release','tag_push','merge_request',
        'repo:push','Push Hook','Tag Push Hook','Merge Request Hook') THEN event END,
    CASE WHEN octet_length(outcome)<=20 THEN outcome END,
    CASE WHEN typeof(count)='integer' THEN count END
FROM main.webhook_deliveries WHERE app_id=? ORDER BY id DESC LIMIT ?`

func (s *Store) ListWebhookReceipts(ctx context.Context, domain string, limit int) (WebhookReceipts, error) {
	if limit < 1 || limit > MaxWebhookReceipts {
		return WebhookReceipts{}, ErrInvalidFilter
	}
	key, id, err := s.triggerOwner(ctx, domain)
	if err != nil {
		return WebhookReceipts{}, err
	}
	if err := s.triggerColumns(ctx, "webhook_deliveries", receiptColumns); err != nil {
		return WebhookReceipts{}, err
	}
	rows, err := s.db.QueryContext(ctx, receiptRows, id, limit)
	if err != nil {
		return WebhookReceipts{}, readError(ctx, err)
	}
	defer rows.Close()
	items := make([]WebhookReceipt, 0)
	for rows.Next() {
		var row WebhookReceipt
		if err := rows.Scan(&row.ID, &row.ReceivedAt, &row.Provider, &row.Event, &row.Outcome, &row.Count); err != nil {
			return WebhookReceipts{}, readError(ctx, err)
		}
		if !validTriggerTime(row.ReceivedAt, true) {
			return WebhookReceipts{}, ErrRead
		}
		row.ReceivedAt = *isoOffset(&row.ReceivedAt)
		items = append(items, row)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return WebhookReceipts{}, err
	}
	return WebhookReceipts{Domain: key, Items: items, Total: len(items)}, nil
}
