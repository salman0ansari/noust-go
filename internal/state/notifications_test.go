// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Intentionally no payload, provider, notification ID, subject, error, etc.
// This test must not require any of those columns to read the projection.
const metadataOnly = `CREATE TABLE notification_deliveries(
    id INTEGER PRIMARY KEY, state TEXT, channel TEXT, attempts INTEGER,
    created_at REAL, updated_at REAL, next_attempt_at REAL, held_for TEXT
);`

func deliverySnapshot(t *testing.T, statements string) string {
	t.Helper()
	return testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(statements); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRecordedDeliveryBoundsAndTotals(t *testing.T) {
	ctx := context.Background()
	path := deliverySnapshot(t, metadataOnly+`
        WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<503)
        INSERT INTO notification_deliveries
        SELECT n, CASE WHEN n IN (1,2) THEN 'held' ELSE 'sent' END,
            CASE WHEN n IN (1,3) THEN 'ops-test' ELSE 'scope_b' END,0,
            1000-n,1001-n,NULL,CASE n WHEN 1 THEN 'flood' WHEN 2 THEN 'summary' END
        FROM seq;`)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, path)
	s := openSnapshot(t, path)
	held, ops, absent := "held", "ops-test", "absent"
	for _, tc := range []struct {
		f           DeliveryFilter
		count       int
		first, last int64
	}{
		{DeliveryFilter{}, 100, 503, 404},
		{DeliveryFilter{Limit: 500}, 500, 503, 4},
		{DeliveryFilter{State: &held}, 2, 2, 1},
		{DeliveryFilter{Channel: &ops}, 2, 3, 1},
		{DeliveryFilter{Channel: &ops, State: &held, Limit: 1}, 1, 1, 1},
		{DeliveryFilter{Channel: &absent}, 0, 0, 0},
	} {
		got, err := s.ListNotificationDeliveries(ctx, tc.f)
		if err != nil || got.Counts != (DeliveryCounts{Held: 2, Sent: 501}) || got.Items == nil || len(got.Items) != tc.count {
			t.Fatalf("count mismatch: %v %+v, %d", err, got.Counts, len(got.Items))
		}
		if tc.count > 0 && (got.Items[0].ID != tc.first || got.Items[len(got.Items)-1].ID != tc.last) {
			t.Fatal("order or filtering differs from ledger")
		}
		for _, d := range got.Items {
			if d.CanRetry || (d.State == "held" && d.HeldFor == nil) {
				t.Fatal("unexpected capabilities or held metadata")
			}
		}
	}
	for _, f := range []DeliveryFilter{{Limit: -1}, {Limit: 501}} {
		if _, err := s.ListNotificationDeliveries(ctx, f); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal(err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ListNotificationDeliveries(cancelled, DeliveryFilter{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListNotificationDeliveries(ctx, DeliveryFilter{}); !errors.Is(err, ErrRead) {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 || fileDigest(t, path) != before {
		t.Fatal("source changed or sidecars created")
	}
}

func TestRecordedDeliveryUnavailableIsNotEmpty(t *testing.T) {
	ctx := context.Background()
	empty := openSnapshot(t, deliverySnapshot(t, metadataOnly))
	got, err := empty.ListNotificationDeliveries(ctx, DeliveryFilter{})
	if err != nil || got.Items == nil || len(got.Items) != 0 || got.Counts != (DeliveryCounts{}) {
		t.Fatal("empty ledger must still include all counts")
	}
	for _, ddl := range []string{
		"",
		"CREATE VIEW notification_deliveries AS SELECT 1 AS id",
		metadataOnly + "ALTER TABLE notification_deliveries DROP COLUMN channel",
		metadataOnly + "ALTER TABLE notification_deliveries DROP COLUMN held_for; ALTER TABLE notification_deliveries ADD COLUMN held_for TEXT AS ('PRIVATE')",
	} {
		s := openSnapshot(t, deliverySnapshot(t, ddl))
		if _, err := s.ListNotificationDeliveries(ctx, DeliveryFilter{}); !errors.Is(err, ErrSchema) {
			t.Fatal(err)
		}
	}
	for _, edit := range []string{
		"state='PRIVATE'", "held_for='PRIVATE'", "attempts='PRIVATE'", "attempts=-1",
		"created_at='PRIVATE'", "updated_at=1e999", "next_attempt_at=-1e999", "id=-1",
	} {
		path := deliverySnapshot(t, metadataOnly+`
            INSERT INTO notification_deliveries VALUES(1,'held','ops',0,100,200,250,'quiet'),(2,'sent','ops',1,101,102,NULL,NULL);
            UPDATE notification_deliveries SET `+edit+` WHERE id=1;`)
		s := openSnapshot(t, path)
		if got, err := s.ListNotificationDeliveries(ctx, DeliveryFilter{}); !errors.Is(err, ErrRead) || strings.Contains(err.Error(), "PRIVATE") || got.Items != nil {
			t.Fatalf("malformed %s must not leak errors or partial rows", edit)
		}
	}
	if validDeliveryTime(math.NaN()) {
		t.Fatal("NaN timestamp accepted")
	}
}
