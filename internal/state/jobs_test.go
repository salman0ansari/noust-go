// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func jobSnapshot(t *testing.T, edit string) string {
	t.Helper()
	ddl, err := os.ReadFile("../jobs/testdata/jobs.sql")
	if err != nil {
		t.Fatal(err)
	}
	return testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(string(ddl) + edit); err != nil {
			t.Fatal(err)
		}
	})
}

func TestJobHistory(t *testing.T) {
	path := jobSnapshot(t, "")
	before := fileDigest(t, path)
	s := openSnapshot(t, path)
	ctx := context.Background()
	for _, tc := range []struct {
		filter JobFilter
		want   []string
	}{
		{JobFilter{}, []string{"c3", "b2", "f00d", "a1", "deadcafe"}},
		{JobFilter{Limit: 1}, []string{"c3"}},
		{JobFilter{Status: "pending"}, []string{"a1"}},
		{JobFilter{Domain: "app.example.test"}, []string{"b2", "f00d"}},
		{JobFilter{Domain: "APP.example.test"}, []string{}},
		{JobFilter{Domain: "app.example.test", Status: "running", Limit: 1}, []string{"f00d"}},
		{JobFilter{Domain: "removed.example.test"}, []string{"deadcafe"}},
	} {
		jobs, active, err := s.ListJobs(ctx, tc.filter)
		ids := make([]string, 0, len(jobs))
		for _, j := range jobs {
			ids = append(ids, j.ID)
		}
		if err != nil || !slices.Equal(ids, tc.want) || active != 2 {
			t.Errorf("%+v: %v, %d active, %v", tc.filter, ids, active, err)
		}
	}
	active, err := s.ListActiveJobs(ctx)
	if err != nil || len(active) != 2 || active[0].ID != "f00d" || active[1].ID != "a1" {
		t.Fatalf("active rows: %v", err)
	}
	j, err := s.GetJob(ctx, "deadcafe")
	if err != nil || j.CreatedAt != "2026-01-02T12:00:00+00:00" ||
		j.StartedAt == nil || *j.StartedAt != "2026-01-02T12:00:01.123000+05:30" ||
		j.CompletedAt == nil || *j.CompletedAt != "2026-01-02T12:00:02+00:00" ||
		j.DeploymentID == nil || *j.DeploymentID != 17 {
		t.Fatalf("job projection: %v", err)
	}
	if _, err := s.GetJob(ctx, "eeee"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing job: %v", err)
	}
	for _, id := range []string{"", "DEADCAFE", "abcdefg", strings.Repeat("f", 37)} {
		if _, err := s.GetJob(ctx, id); !errors.Is(err, ErrInvalidFilter) {
			t.Fatalf("invalid id: %v", err)
		}
	}
	for _, f := range []JobFilter{{Limit: -1}, {Limit: 101}, {Status: "succeeded"}, {Status: "queued"}} {
		if _, _, err := s.ListJobs(ctx, f); !errors.Is(err, ErrInvalidFilter) {
			t.Fatalf("invalid filter: %v", err)
		}
	}
	if fileDigest(t, path) != before {
		t.Fatal("job reads modified the snapshot")
	}
}

func TestJobResultIsOnlyAnIntegerLink(t *testing.T) {
	s := openSnapshot(t, jobSnapshot(t, `
		UPDATE jobs SET result_json='{"deployment_id":"17"}' WHERE id='deadcafe';
		UPDATE jobs SET result_json='{"deployment_id":17.0}' WHERE id='f00d';
		UPDATE jobs SET result_json='{"deployment_id":true}' WHERE id='a1';
		UPDATE jobs SET result_json='{"deployment_id":9223372036854775808}' WHERE id='b2';
		UPDATE jobs SET result_json='[{"deployment_id":17}]' WHERE id='c3';`))
	items, _, err := s.ListJobs(context.Background(), JobFilter{})
	if err != nil || len(items) != 5 {
		t.Fatal("unrecognized result prevented reading history")
	}
	for _, j := range items {
		if j.DeploymentID != nil {
			t.Fatal("coerced a non-integer result or lost precision")
		}
	}
}

func TestJobReadFailures(t *testing.T) {
	ctx := context.Background()
	failAll := func(t *testing.T, ctx context.Context, s *Store, want error) {
		t.Helper()
		_, _, pageErr := s.ListJobs(ctx, JobFilter{})
		_, activeErr := s.ListActiveJobs(ctx)
		_, oneErr := s.GetJob(ctx, "a1")
		for _, err := range []error{pageErr, activeErr, oneErr} {
			if !errors.Is(err, want) || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("expected sanitized error %v", want)
			}
		}
	}
	failAll(t, ctx, openSnapshot(t, testSnapshot(t, nil)), ErrSchema)
	view := jobSnapshot(t, "ALTER TABLE jobs RENAME TO originals; CREATE VIEW jobs AS SELECT * FROM originals")
	failAll(t, ctx, openSnapshot(t, view), ErrSchema)
	for _, bad := range []string{
		"ALTER TABLE jobs DROP COLUMN result_json",
		"UPDATE jobs SET progress='private-marker' WHERE id='a1'",
		"UPDATE jobs SET domain='private-marker/path' WHERE id='a1'",
		"UPDATE jobs SET started_at='private-marker' WHERE id='a1'",
	} {
		failAll(t, ctx, openSnapshot(t, jobSnapshot(t, bad)), ErrRead)
	}
	s := openSnapshot(t, jobSnapshot(t, ""))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	failAll(t, cancelled, s, context.Canceled)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	failAll(t, ctx, s, ErrRead)
}

func TestJobPageBounds(t *testing.T) {
	s := openSnapshot(t, jobSnapshot(t, `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2050)
		INSERT INTO jobs (id,type,name,status,created_at)
		SELECT printf('%08x',i),'custom','Task','pending','2026-01-01T00:00:00Z' FROM n;`))
	ctx := context.Background()
	for _, limit := range []int{0, 100} {
		items, active, err := s.ListJobs(ctx, JobFilter{Limit: limit})
		if limit == 0 {
			limit = 50
		}
		if err != nil || len(items) != limit || active != 2052 {
			t.Fatalf("page: %v, %d, %d", err, len(items), active)
		}
	}
	items, err := s.ListActiveJobs(ctx)
	if !errors.Is(err, ErrRead) || items != nil {
		t.Fatal("oversized snapshot reported partial active jobs")
	}
}
