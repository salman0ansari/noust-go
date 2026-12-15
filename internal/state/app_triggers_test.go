// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
)

func triggerStore(t *testing.T, extra string) *Store {
	t.Helper()
	schema, err := os.ReadFile("testdata/app_triggers.sql")
	if err != nil {
		t.Fatal(err)
	}
	return openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(string(schema) + extra); err != nil {
			t.Fatal(err)
		}
	}))
}

func TestTriggerMalformedOrMissing(t *testing.T) {
	ctx := context.Background()
	const domain = "app.example.test"
	for _, test := range []struct{ kind, sql string }{
		{"source", "DROP TABLE app_source"},
		{"source", "DROP TABLE app_source; CREATE VIEW app_source AS SELECT id app_id FROM apps"},
		{"source", "ALTER TABLE app_source RENAME COLUMN lfs TO old_lfs; ALTER TABLE app_source ADD COLUMN lfs TEXT GENERATED ALWAYS AS (old_lfs)"},
		{"source", "UPDATE app_source SET submodules=2"},
		{"source", "UPDATE app_source SET lfs='unrecognized'"},
		{"source", "UPDATE app_source SET watch_paths='[1]'"},
		{"source", "UPDATE app_source SET watch_paths=json_array('!')"},
		{"source", "UPDATE app_source SET watch_paths=json_array('x'||char(0)||'y')"},
		{"source", "UPDATE app_source SET watch_paths='{}'"},
		{"source", "UPDATE app_source SET watch_paths='malformed'"},
		{"source", "UPDATE app_source SET watch_paths=json_array(printf('%0301d',1))"},
		{"source", "UPDATE app_source SET watch_paths='[' || replace(printf('%100s',''),' ', '\"x\",') || '\"y\"]'"},
		{"schedule", "UPDATE update_schedules SET last_run_at='not-public'"},
		{"schedule", "UPDATE update_schedules SET last_run_at='2026-10-01T01:02:03'"},
		{"schedule", "UPDATE update_schedules SET last_outcome='not-public'"},
		{"schedule", "UPDATE update_schedules SET calendar=printf('%0129d',1)"},
		{"schedule", "UPDATE update_schedules SET calendar=zeroblob(1024)"},
		{"schedule", "UPDATE update_schedules SET last_deployment_id=-1"},
		{"schedule", "UPDATE update_schedules SET enabled=2"},
		{"history", "UPDATE webhook_deliveries SET count=0 WHERE id=1"},
		{"history", "UPDATE webhook_deliveries SET count=9007199254740992 WHERE id=1"},
		{"history", "UPDATE webhook_deliveries SET received_at='2026-11-03T00:00:00+24:00'"},
		{"history", "UPDATE webhook_deliveries SET received_at='2026-02-31T00:00:00'"},
		{"history", "UPDATE webhook_deliveries SET outcome='not-public'"},
		{"history", "ALTER TABLE webhook_deliveries DROP COLUMN provider"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			s := triggerStore(t, test.sql)
			var err error
			switch test.kind {
			case "source":
				_, err = s.GetAppSourceOptions(ctx, domain)
			case "schedule":
				_, err = s.GetAppUpdateSchedule(ctx, domain)
			case "history":
				var result WebhookReceipts
				result, err = s.ListWebhookReceipts(ctx, domain, 50)
				if len(result.Items) > 0 {
					t.Fatal("partial page on error")
				}
			}
			if !errors.Is(err, ErrSchema) && !errors.Is(err, ErrRead) {
				t.Fatalf("%s: %v", test.sql, err)
			}
		})
	}
}

func TestTriggerCalendarSubset(t *testing.T) {
	for _, cal := range []string{
		"*-*-* *:00:00", "*-*-* 03:00:00", "Sun *-*-* 03:00:00", "*-*-01 03:00:00",
		"Mon..Fri 07:05 UTC", "Mon,Thu 2027-03-18 00:00:00", "*:0/5:00",
	} {
		if !recordedCalendar.MatchString(cal) {
			t.Errorf("valid recorded calendar withheld: %q", cal)
		}
	}
	for _, cal := range []string{"not-public", "daily", "private.example.test:80", "192.0.2.1:80", "1234567:30", "/path:30", "09:00\n"} {
		if recordedCalendar.MatchString(cal) {
			t.Errorf("unexpected calendar allowed: %q", cal)
		}
	}
}

func TestTriggerScopeAndLimits(t *testing.T) {
	ctx := context.Background()
	const domain = "app.example.test"
	s := triggerStore(t, `
		UPDATE update_schedules SET last_deployment_id=2,calendar='not-public';
		UPDATE webhook_deliveries SET provider='not-public',event='not-public' WHERE app_id=2;
		WITH RECURSIVE x(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM x WHERE n<101)
		INSERT INTO webhook_deliveries(app_id,received_at,outcome)
		SELECT 1,'2026-04-26T03:00:00','ping' FROM x;`)
	schedule, err := s.GetAppUpdateSchedule(ctx, domain)
	if err != nil || !schedule.Scheduled || schedule.LastDeploymentID != nil || schedule.Calendar != nil {
		t.Fatal(schedule, err)
	}
	recs, err := s.ListWebhookReceipts(ctx, domain, 100)
	if err != nil || recs.Total != 2 || recs.Items[1].Provider != nil || recs.Items[1].Event != nil {
		t.Fatal(recs, err)
	}
	all, err := s.ListWebhookReceipts(ctx, "static.example.test", 100)
	if err != nil || all.Total != 100 || all.Items[0].ID != 104 || all.Items[99].ID != 5 {
		t.Fatal(all.Total, err)
	}
	for _, limit := range []int{0, -1, 101} {
		if _, err := s.ListWebhookReceipts(ctx, domain, limit); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal(err)
		}
	}
	for _, domain := range []string{"*.example.test", "x.test:80", "127.0.0.1", "./app.example.test"} {
		if _, err := s.GetAppSourceOptions(ctx, domain); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal(err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.GetAppUpdateSchedule(cancelled, domain); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
