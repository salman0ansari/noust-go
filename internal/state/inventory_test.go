// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestInventoryProjectionAndFilters(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, nil))
	ctx := context.Background()
	all, err := s.ListApps(ctx, AppFilter{})
	if err != nil || all.Total != 2 || len(all.Apps) != 2 {
		t.Fatalf("inventory: %+v %v", all, err)
	}
	dynamic, static := all.Apps[0], all.Apps[1]
	if dynamic.Domain != "app.example.test" || dynamic.Status != "unknown" || dynamic.Active || dynamic.Enabled ||
		dynamic.Unit == nil || *dynamic.Unit != "app.service" || dynamic.RunAs == nil || *dynamic.RunAs != "www-data" ||
		dynamic.Port == nil || *dynamic.Port != 9050 || dynamic.ServingPort == nil || *dynamic.ServingPort != 9051 ||
		dynamic.LastDeployment == nil || dynamic.LastDeployment.ID != 3 || dynamic.LastDeployment.FinishedAt != nil ||
		!reflect.DeepEqual(dynamic.Tags, []string{"live", "web"}) || dynamic.StartCommand != nil || dynamic.BuildCommand == nil {
		t.Fatalf("dynamic: %+v", dynamic)
	}
	if static.Status != "static" || static.Port != nil || static.ServingPort != nil || static.Unit != nil ||
		static.Source == nil || *static.Source != "https://git.example.test/static.git" ||
		static.Tags == nil || len(static.Tags) != 0 || static.Team != nil || static.LastDeployment == nil ||
		static.LastDeployment.FinishedAt == nil || *static.LastDeployment.FinishedAt != "2026-01-02T00:00:01+00:00" {
		t.Fatalf("static: %+v", static)
	}
	app, err := s.GetApp(ctx, " APP.EXAMPLE.TEST ")
	if err != nil || !reflect.DeepEqual(dynamic, app) {
		t.Fatalf("app detail: %+v %v", app, err)
	}
	if _, err := s.GetApp(ctx, "missing.test"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	filter := AppFilter{Team: "Demo ", Project: " shop", Environment: "production", Tag: " WEB "}
	got, err := s.ListApps(ctx, filter)
	if err != nil || !reflect.DeepEqual(got.Apps, []AppInfo{dynamic}) || got.Total != 1 {
		t.Fatalf("filtered list: %+v %v", got, err)
	}
	for _, f := range []AppFilter{{Team: "not-demo"}, {Environment: "staging"}, {Project: "other"}, {Tag: "absent"}} {
		empty, err := s.ListApps(ctx, f)
		if err != nil || empty.Total != 0 || empty.Apps == nil || len(empty.Apps) != 0 {
			t.Fatalf("should not match: %+v %v", empty, err)
		}
	}
	if _, err := s.ListApps(ctx, AppFilter{Tag: "bad tag"}); !errors.Is(err, ErrInvalidFilter) {
		t.Fatal(err)
	}
}

func TestInventoryEdgeCases(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		_, err := db.Exec(`
			UPDATE apps SET app_type='docker-compose' WHERE id=2;
			UPDATE apps SET app_type='php-fpm' WHERE id=1;
			INSERT INTO services (id, app_id, name, user) VALUES (20,2,'extra.service','www-data');
			DELETE FROM deployments WHERE id=2;
			INSERT INTO deployments (id,domain,status,triggered_by,started_at,cancelled_at) VALUES
			  (4,'app.example.test','failed','panel','2026-01-03T00:00:00Z','2026-01-03T00:00:05Z');
		`)
		if err != nil {
			t.Fatal(err)
		}
	}))
	got, err := s.ListApps(context.Background(), AppFilter{})
	if err != nil || len(got.Apps) != 2 {
		t.Fatalf("duplicate service rows: %+v %v", got, err)
	}
	compose, php := got.Apps[0], got.Apps[1]
	if compose.ServingPort == nil || *compose.ServingPort != 9050 || compose.LastDeployment == nil ||
		compose.LastDeployment.ID != 4 || !compose.LastDeployment.Cancelled ||
		php.Status != "unknown" || php.LastDeployment != nil {
		t.Fatalf("edge cases: %+v", got)
	}
}

func TestHistoryOrderingAndCursors(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`
			INSERT INTO deployments (id,domain,status,triggered_by,started_at,schema_changed) VALUES
			(4,'app.example.test','success','webhook','2026-01-01T00:00:00Z',1),
			(5,'removed.example.test','success','cli','2026-01-01T00:00:00Z',0);
		`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	filter := DeploymentFilter{Domain: "App.example.TEST", Limit: 2}
	page, err := s.ListDeployments(ctx, filter)
	if err != nil || page.Total != 3 || len(page.Items) != 2 || page.Items[0].ID != 4 || page.Items[1].ID != 3 ||
		page.NextBeforeID == nil || *page.NextBeforeID != 3 {
		t.Fatalf("first page: %+v %v", page, err)
	}
	filter.BeforeID = page.NextBeforeID
	page, err = s.ListDeployments(ctx, filter)
	if err != nil || page.Total != 3 || len(page.Items) != 1 || page.Items[0].ID != 1 || page.NextBeforeID != nil ||
		!reflect.DeepEqual(page.Items[0].SchemaChangedBetween, []int64{3, 4}) {
		t.Fatalf("second page: %+v %v", page, err)
	}
	detail, err := s.GetDeployment(ctx, 1)
	if err != nil || !reflect.DeepEqual(detail, page.Items[0]) || detail.RollbackAvailable || detail.Hooks == nil {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	filter.BeforeID = &detail.ID
	page, err = s.ListDeployments(ctx, filter)
	if err != nil || page.Total != 3 || page.Items == nil || len(page.Items) != 0 || page.NextBeforeID != nil {
		t.Fatalf("empty page: %+v %v", page, err)
	}
	recent, err := s.ListRecentDeployments(ctx, "app.example.test")
	if err != nil || len(recent) != 3 || recent[0].ID != 3 || recent[1].ID != 4 || recent[2].ID != 1 {
		t.Fatalf("recent: %+v %v", recent, err)
	}
	page, err = s.ListDeployments(ctx, DeploymentFilter{Domain: "app.example.test", Trigger: "webhook", Status: "success"})
	if err != nil || page.Total != 1 || page.Items[0].ID != 4 {
		t.Fatalf("combined filters: %+v %v", page, err)
	}
	page, err = s.ListDeployments(ctx, DeploymentFilter{Status: "failed"})
	if err != nil || page.Total != 0 || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("empty list: %+v %v", page, err)
	}
	deleted, err := s.GetDeployment(ctx, 5)
	if err != nil || deleted.RollbackUnavailableReason == nil || *deleted.RollbackUnavailableReason != "removed.example.test is no longer deployed" {
		t.Fatal("history must survive application removal")
	}
	if _, err := s.GetDeployment(ctx, 6); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestHistoryBounds(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`
			WITH RECURSIVE attempts(n) AS (
			   VALUES(1) UNION ALL SELECT n+1 FROM attempts WHERE n<20000
			)
			INSERT INTO deployments(domain,status,triggered_by,started_at)
			SELECT 'app.example.test','success','panel','2026-02-01T00:00:00Z' FROM attempts;
		`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	recent, err := s.ListRecentDeployments(ctx, "app.example.test")
	if err != nil || len(recent) != 200 || recent[0].ID != 20003 || recent[199].ID != 19804 {
		t.Fatalf("recent cap: %d %v", len(recent), err)
	}
	page, err := s.ListDeployments(ctx, DeploymentFilter{Trigger: "cli"})
	if err != nil || page.Total != 0 {
		t.Fatalf("trigger must follow history cap: %d %v", page.Total, err)
	}
	page, err = s.ListDeployments(ctx, DeploymentFilter{Domain: "static.example.test"})
	if err != nil || page.Total != 1 {
		t.Fatalf("domain must precede history cap: %d %v", page.Total, err)
	}
	page, err = s.ListDeployments(ctx, DeploymentFilter{})
	if err != nil || page.Total != 20000 || len(page.Items) != DefaultPageLimit || page.NextBeforeID == nil {
		t.Fatalf("default page: %d %v", page.Total, err)
	}
}

func TestNormalizationAndFilterValidation(t *testing.T) {
	for _, raw := range []string{"", "a..b", "https://example.test", "example.test:80", "a.example/", "-a.b", "a.-b", "a.b-", "*.test", strings.Repeat("x", 64) + ".test"} {
		if _, err := NormalizeDomain(raw); !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("invalid domain %q: %v", raw, err)
		}
	}
	for _, raw := range []string{"", "x/y", "hello world", ".test", "x-", strings.Repeat("x", 33)} {
		if _, err := NormalizeTag(raw); !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("invalid tag %q: %v", raw, err)
		}
	}
	if d, err := NormalizeDomain(" LOCALHOST "); err != nil || d != "localhost" {
		t.Fatal(d, err)
	}
	if tag, err := NormalizeTag(" A-b_C.1 "); err != nil || tag != "a-b_c.1" {
		t.Fatal(tag, err)
	}
	for _, filter := range []DeploymentFilter{{Domain: "bad/host"}, {Status: "cancelled"}, {Trigger: "job"}, {Limit: -1}, {Limit: MaxPageLimit + 1}} {
		if _, err := filter.validated(); !errors.Is(err, ErrInvalidFilter) {
			t.Fatal(filter, err)
		}
	}
	for raw, want := range map[string]string{
		"2025-01-01T02:03:04Z":         "2025-01-01T02:03:04+00:00",
		"2025-02-03 12:34:56.01+05:30": "2025-02-03T12:34:56.010000+05:30",
		"not-a-timestamp":              "not-a-timestamp",
	} {
		if got := isoOffset(&raw); got == nil || *got != want {
			t.Fatalf("timestamp %q", raw)
		}
	}
	for _, raw := range []string{"not a URL", "/private/path", "ssh://git.example.test/x", "https://", "http://bad host/git"} {
		if publicSource(&raw) != nil {
			t.Fatal("unrecognized source exposed")
		}
	}
}

func TestCLIFieldsStayOffWire(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec("UPDATE apps SET status='stopped', deployed_at='2026-04-02T00:00:00', ssl_enabled=0"); err != nil {
			t.Fatal(err)
		}
	}))
	app, err := s.GetApp(context.Background(), "static.example.test")
	if err != nil || app.Status != "static" || app.StoredStatus != "stopped" || !app.IsStatic || app.SSLEnabled ||
		app.DeployedAt == nil || *app.DeployedAt != "2026-04-02T00:00:00" {
		t.Fatalf("CLI projection: %+v %v", app, err)
	}
	data, err := json.Marshal(app)
	if err != nil || strings.Contains(string(data), "stopped") || strings.Contains(string(data), "2026-04-02") {
		t.Fatal("CLI fields on the API wire")
	}
}
