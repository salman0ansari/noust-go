// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func cronSnapshot(t *testing.T, statements string) string {
	t.Helper()
	return testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(statements); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCronHistorySnapshot(t *testing.T) {
	script, err := os.ReadFile("testdata/cron_history.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := cronSnapshot(t, string(script))
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	before := fileDigest(t, path)
	s := openSnapshot(t, path)
	ctx := context.Background()
	got, err := s.ListCronHistory(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Compare the entire JSON object, not just a handful of private field
	// names. This pins nulls vs zero, the old record, ties and recorded late.
	const expected = `{"snapshot":true,"total":4,"days":30,"items":[
	    {"id":4,"run_at":"2026-12-02T14:30:00+01:00","started_at":null,"finished_at":null,
	     "retired_at":"2026-12-02T13:31:00+00:00","result":"unknown","exit_code":null,"late":false,"ok":false},
	    {"id":3,"run_at":"2026-12-02T14:30:00+01:00","started_at":"2026-12-02T13:40:00+00:00","finished_at":"2026-12-02T13:41:00+00:00",
	     "retired_at":"2026-12-02T13:41:02+00:00","result":"exit-code","exit_code":2,"late":true,"ok":false},
	    {"id":2,"run_at":"2026-12-01T14:30:00+05:30","started_at":"2026-12-01T09:00:00+00:00","finished_at":"2026-12-01T09:00:04+00:00",
	     "retired_at":"2026-12-01T09:00:06+00:00","result":"success","exit_code":0,"late":false,"ok":true},
	    {"id":1,"run_at":"2024-02-29T10:30:00-06:00","started_at":"2024-02-29T16:30:02+00:00","finished_at":"2024-02-29T16:32:02+00:00",
	     "retired_at":"2024-02-29T16:32:03+00:00","result":"timeout","exit_code":null,"late":false,"ok":false}
	]}`
	doc, err := json.Marshal(got)
	if err != nil || strings.Contains(string(doc), "PRIVATE") {
		t.Fatal("unserializable or unredacted history")
	}
	var actual, want map[string]any
	if json.Unmarshal(doc, &actual) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(actual, want) {
		t.Fatal("history differs from the recorded public projection")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ListCronHistory(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListCronHistory(ctx, 1); !errors.Is(err, ErrRead) {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 || fileDigest(t, path) != before {
		t.Fatal("source changed or sidecars created")
	}
}

// Deliberately no names, commands, output, identities or service columns.
// The projection must work even when the private columns do not exist.
const cronMetadata = `CREATE TABLE cron_once_history(
    id INTEGER PRIMARY KEY, run_at TEXT, started_at TEXT, finished_at TEXT,
    retired_at TEXT, result TEXT, exit_code INTEGER, late INTEGER
);`

func TestCronHistoryOrderingAndLimit(t *testing.T) {
	// Record 1 sorts first by the stored timestamp, but not by its UTC
	// conversion or ID. All other records share a due time.
	path := cronSnapshot(t, cronMetadata+`
	    WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<503)
	    INSERT INTO cron_once_history
	    SELECT n, CASE WHEN n=1 THEN '2026-12-02T00:00:00+05:30' ELSE '2026-12-01T23:00:00-06:00' END,
	        NULL,NULL,'2026-12-02T05:31:00+00:00','exit-code',255,0 FROM seq;`)
	s := openSnapshot(t, path)
	ctx := context.Background()
	for _, tc := range []struct {
		limit, count int
		last         int64
	}{{0, 100, 405}, {1, 1, 1}, {2, 2, 503}, {500, 500, 5}} {
		page, err := s.ListCronHistory(ctx, tc.limit)
		if err != nil || page.Total != 503 || len(page.Items) != tc.count ||
			page.Items[0].ID != 1 || page.Items[tc.count-1].ID != tc.last {
			t.Fatalf("incorrect total, limit or ordering for limit %d: %v", tc.limit, err)
		}
	}
	for _, limit := range []int{-1, 501} {
		if _, err := s.ListCronHistory(ctx, limit); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal(err)
		}
	}
}

func TestCronHistoryEmptyAndUnavailable(t *testing.T) {
	ctx := context.Background()
	s := openSnapshot(t, cronSnapshot(t, cronMetadata))
	empty, err := s.ListCronHistory(ctx, 0)
	if err != nil || empty.Items == nil || len(empty.Items) != 0 || !empty.Snapshot || empty.Total != 0 || empty.Days != 30 {
		t.Fatal("empty history must be a real empty array")
	}
	for _, ddl := range []string{
		"",
		"CREATE VIEW cron_once_history AS SELECT 'PRIVATE' AS result",
		cronMetadata + "ALTER TABLE cron_once_history DROP COLUMN late",
		strings.Replace(cronMetadata, "exit_code INTEGER", "exit_code TEXT", 1),
		strings.Replace(cronMetadata, "result TEXT", "result TEXT AS ('PRIVATE') STORED", 1),
		strings.Replace(cronMetadata, "PRIMARY KEY", "", 1),
	} {
		db := openSnapshot(t, cronSnapshot(t, ddl))
		if _, err := db.ListCronHistory(ctx, 1); !errors.Is(err, ErrSchema) {
			t.Fatal("missing, derived or incomplete ledger was not refused")
		}
	}
}

func TestCronHistoryInvalidMetadata(t *testing.T) {
	const seed = cronMetadata + `
		INSERT INTO cron_once_history VALUES
		(1,'2026-12-01T11:00:01+01:00',NULL,NULL,'2026-12-01T10:04:00+00:00','success',0,0),
		(2,'2026-12-02T11:00:01+01:00',NULL,NULL,'2026-12-02T10:04:00+00:00','success',0,0);
		UPDATE cron_once_history SET `
	for _, edit := range []string{
		"id=0", "id=9007199254740992", "exit_code=-1", "exit_code=256", "exit_code='PRIVATE'",
		"late=2", "late=0.5", "late=NULL", "result='PRIVATE'", "result='success'||char(0)||'PRIVATE'",
		"result=zeroblob(65536)", "result='SUCCESS'", "result=NULL", "run_at='PRIVATE'",
		"run_at='2026-12-01T11:00:01+24:00'", "run_at='2026-12-01T11:00:01-01:60'",
		"started_at='0000-12-01T10:00:01+00:00'", "started_at='2026-12-01T10:00:01+05:30'",
		"finished_at='2026-02-29T10:00:02+00:00'", "finished_at='2026-12-01T25:01:01+00:00'",
		"retired_at=NULL", "retired_at='2026-12-01T10:00:01-00:00'", "retired_at='2026-12-01T10:00:01+00:00'||char(0)",
	} {
		db := openSnapshot(t, cronSnapshot(t, seed+edit+" WHERE id=1;"))
		got, err := db.ListCronHistory(context.Background(), 0)
		if !errors.Is(err, ErrRead) || strings.Contains(err.Error(), "PRIVATE") || got.Items != nil {
			t.Fatalf("invalid %s: wanted sanitized error and no partial rows", edit)
		}
	}
}
