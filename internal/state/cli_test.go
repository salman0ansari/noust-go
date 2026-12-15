// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestCLIOptionalTables(t *testing.T) {
	ctx := context.Background()
	db := openSnapshot(t, testSnapshot(t, nil))
	if _, err := db.InventoryCounts(ctx, "unknown"); !errors.Is(err, ErrInvalidFilter) {
		t.Fatalf("unexpected group: %v", err)
	}
	for _, kind := range []string{"team", "project", "environment"} {
		inv, err := db.InventoryCounts(ctx, kind)
		if err != nil {
			t.Fatal(err)
		}
		if n := inv.Resources(1)["apps"]; n == nil || *n != 1 {
			t.Fatalf("wrong app count for %s: %v", kind, n)
		}
		if inv.Resources(1)["sites"] != nil || inv.Members(1) != nil {
			t.Fatal("missing counts must be unknown, not zero")
		}
	}
	if site, dbs, err := db.AppRelations(ctx, "app.example.test"); site != nil || dbs != nil || err != nil {
		t.Fatalf("missing relations: %v %v %v", site, dbs, err)
	}
	if _, _, err := db.AppRelations(ctx, "a/b"); !errors.Is(err, ErrInvalidFilter) {
		t.Fatalf("invalid domain: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := db.AppRelations(cancelled, "app.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
	if _, err := db.InventoryCounts(cancelled, "team"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled counts: %v", err)
	}
}

func TestCLIRejectInvalidRelations(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		script string
		want   error
	}{
		{"CREATE VIEW sites AS SELECT 1 AS app_id", ErrSchema},
		{"CREATE VIEW databases AS SELECT 1 AS app_id", ErrSchema},
		{"CREATE TABLE sites (app_id INTEGER)", ErrRead},
		{"CREATE TABLE databases (app_id INTEGER)", ErrRead},
	} {
		db := openSnapshot(t, testSnapshot(t, func(setup *sql.DB) {
			if _, err := setup.Exec(tc.script); err != nil {
				t.Fatal(err)
			}
		}))
		if _, _, err := db.AppRelations(ctx, "app.example.test"); !errors.Is(err, tc.want) {
			t.Fatalf("%s: relation error %v, want %v", tc.script, err, tc.want)
		}
		if _, err := db.InventoryCounts(ctx, "team"); !errors.Is(err, tc.want) {
			t.Fatalf("%s: count error %v, want %v", tc.script, err, tc.want)
		}
	}
}

func TestCLIConversionErrorDoesNotEchoCell(t *testing.T) {
	ctx := context.Background()
	db := openSnapshot(t, testSnapshot(t, func(setup *sql.DB) {
		_, err := setup.Exec(`CREATE TABLE sites (id INTEGER PRIMARY KEY,app_id INTEGER,
		project_id,environment_id,webserver TEXT,ssl_enabled,config_path TEXT);
		INSERT INTO sites VALUES (1,2,'PRIVATE',1,'nginx','PRIVATE','example.conf')`)
		if err != nil {
			t.Fatal(err)
		}
	}))
	_, _, err := db.AppRelations(ctx, "app.example.test")
	_, countErr := db.InventoryCounts(ctx, "project")
	for _, e := range []error{err, countErr} {
		if !errors.Is(e, ErrRead) || strings.Contains(e.Error(), "PRIVATE") {
			t.Fatalf("not a generic read error: %v", e)
		}
	}
}
