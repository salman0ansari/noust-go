// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"math"
	"regexp"
)

const (
	DefaultDeliveryLimit = 100
	MaxDeliveryLimit     = 500
)

// A nil filter is absent. An explicit empty state or channel is invalid.
type DeliveryFilter struct {
	State, Channel *string
	Limit          int
}

type DeliveryCounts struct {
	Retrying int64 `json:"retrying"`
	Held     int64 `json:"held"`
	Sent     int64 `json:"sent"`
	Failed   int64 `json:"failed"`
}

// NotificationDelivery describes a recorded attempt, not a live queue.
// CanRetry is always false: the snapshot has no delivery capability.
type NotificationDelivery struct {
	ID            int64    `json:"id"`
	State         string   `json:"state"`
	Attempts      int64    `json:"attempts"`
	CreatedAt     float64  `json:"created_at"`
	UpdatedAt     float64  `json:"updated_at"`
	NextAttemptAt *float64 `json:"next_attempt_at"`
	HeldFor       *string  `json:"held_for"`
	CanRetry      bool     `json:"can_retry"`
}

type DeliveryHistory struct {
	Items  []NotificationDelivery `json:"items"`
	Counts DeliveryCounts         `json:"counts"`
}

// validators/object_names.py: channel instance names, not addresses.
// The viewer accepts a narrower filter than the Python listing endpoint.
var channelName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Count only fixed states. Never turn unknown database text into a JSON
// key. A bad state anywhere invalidates the totals, even on a filtered page.
const deliveryCounts = `SELECT count(*),
    count(*) FILTER (WHERE state COLLATE BINARY='retrying'),
    count(*) FILTER (WHERE state COLLATE BINARY='held'),
    count(*) FILTER (WHERE state COLLATE BINARY='sent'),
    count(*) FILTER (WHERE state COLLATE BINARY='failed')
    FROM main.notification_deliveries`

// No payload, subject, provider details, notification identifiers, event
// text or errors are selected. Reject mistyped numeric fields rather than
// having database/sql silently convert arbitrary text. Only the three
// documented held reasons may leave SQLite.
const deliveryRows = `SELECT
    CASE WHEN typeof(id)='integer' AND typeof(attempts)='integer'
          AND typeof(created_at) IN ('integer','real')
          AND typeof(updated_at) IN ('integer','real')
          AND typeof(next_attempt_at) IN ('integer','real','null')
          AND (held_for IS NULL OR held_for COLLATE BINARY IN ('quiet','flood','summary'))
         THEN id END,
    state, attempts, created_at, updated_at, next_attempt_at,
    CASE WHEN held_for COLLATE BINARY IN ('quiet','flood','summary') THEN held_for END
    FROM main.notification_deliveries WHERE 1=1`

// ListNotificationDeliveries reads only the operator's immutable snapshot.
// Like DeliveryLedger.recent and counts, filter before limiting but count
// the whole history. A missing ledger is not evidence of zero deliveries.
func (s *Store) ListNotificationDeliveries(ctx context.Context, f DeliveryFilter) (DeliveryHistory, error) {
	if f.Limit == 0 {
		f.Limit = DefaultDeliveryLimit
	}
	if f.Limit < 1 || f.Limit > MaxDeliveryLimit {
		return DeliveryHistory{}, ErrInvalidFilter
	}
	query := deliveryRows
	args := make([]any, 0, 3)
	if f.State != nil {
		switch *f.State {
		case "retrying", "held", "sent", "failed":
		default:
			return DeliveryHistory{}, ErrInvalidFilter
		}
		query += " AND state COLLATE BINARY=?"
		args = append(args, *f.State)
	}
	if f.Channel != nil {
		if !channelName.MatchString(*f.Channel) {
			return DeliveryHistory{}, ErrInvalidFilter
		}
		query += " AND channel COLLATE BINARY=?"
		args = append(args, *f.Channel)
	}
	present, err := s.optionalTable(ctx, "notification_deliveries")
	if err != nil {
		return DeliveryHistory{}, err
	}
	if !present {
		return DeliveryHistory{}, ErrSchema
	}

	// Only read ordinary stored columns, never an expression projecting
	// private data under a familiar name. Validate even the optional
	// filter column so damaged ledgers do not appear as empty successes.
	const schema = `SELECT count(*) FROM pragma_table_xinfo('notification_deliveries','main')
        WHERE hidden=0 AND name IN ('id','state','channel','attempts','created_at','updated_at','next_attempt_at','held_for')`
	var columns int
	if err := s.db.QueryRowContext(ctx, schema).Scan(&columns); err != nil {
		return DeliveryHistory{}, readError(ctx, err)
	}
	if columns != 8 {
		return DeliveryHistory{}, ErrSchema
	}

	var result DeliveryHistory
	c := &result.Counts
	var total int64
	err = s.db.QueryRowContext(ctx, deliveryCounts).Scan(&total, &c.Retrying, &c.Held, &c.Sent, &c.Failed)
	if err := readError(ctx, err); err != nil {
		return DeliveryHistory{}, err
	}
	if total != c.Retrying+c.Held+c.Sent+c.Failed {
		return DeliveryHistory{}, ErrRead
	}

	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id DESC LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return DeliveryHistory{}, readError(ctx, err)
	}
	defer rows.Close()
	result.Items = make([]NotificationDelivery, 0, min(int64(f.Limit), total))
	for rows.Next() {
		var d NotificationDelivery
		if err := rows.Scan(&d.ID, &d.State, &d.Attempts, &d.CreatedAt, &d.UpdatedAt, &d.NextAttemptAt, &d.HeldFor); err != nil {
			return DeliveryHistory{}, readError(ctx, err)
		}
		if d.ID <= 0 || d.Attempts < 0 || !validDeliveryTime(d.CreatedAt) || !validDeliveryTime(d.UpdatedAt) ||
			(d.NextAttemptAt != nil && !validDeliveryTime(*d.NextAttemptAt)) {
			return DeliveryHistory{}, ErrRead
		}
		result.Items = append(result.Items, d)
	}
	if err := readError(ctx, rows.Err()); err != nil {
		return DeliveryHistory{}, err
	}
	return result, nil
}

func validDeliveryTime(seconds float64) bool {
	return !math.IsNaN(seconds) && !math.IsInf(seconds, 0)
}
