// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

func TestUnfilteredHistoryMatchesWindow(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO deployments(id,domain,status,triggered_by,started_at,schema_changed)
            VALUES (4,'app.example.test','success','cli','2026-01-03T00:00:00Z',1),
                   (5,'app.example.test','success','cli','2025-01-03T00:00:00Z',1),
                   (6,'static.example.test','success','cli',NULL,1)`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	// Execute the general time-windowed query with exactly the same
	// parameters as the primary-key shortcut, including empty pages.
	for _, limit := range []int{1, 2, DefaultPageLimit} {
		for _, cursor := range []*int64{nil, ptrID(8), ptrID(4), ptrID(2), ptrID(0)} {
			got, err := s.ListDeployments(ctx, DeploymentFilter{BeforeID: cursor, Limit: limit})
			if err != nil {
				t.Fatal(err)
			}
			want, err := s.deploymentRows(ctx, limit, deploymentPageQuery, "", "", "", cursor, limit+1)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("pagination mismatch: %+v / %+v (%v)", got, want, err)
			}
		}
	}
	app, err := s.GetApp(ctx, "app.example.test")
	if err != nil || app.LastDeployment == nil || app.LastDeployment.ID != 4 {
		t.Fatalf("latest tied deployment: %+v %v", app.LastDeployment, err)
	}
	all, err := s.ListDeployments(ctx, DeploymentFilter{})
	if err != nil || len(all.Items) != 6 {
		t.Fatal(err)
	}
	// Row 4 precedes two items for the same domain in the page. Neither
	// scanning nor modifying one schema history may affect the others.
	if !reflect.DeepEqual(all.Items[2].SchemaChangedBetween, []int64{5}) ||
		!reflect.DeepEqual(all.Items[3].SchemaChangedBetween, []int64{4, 5}) ||
		!reflect.DeepEqual(all.Items[5].SchemaChangedBetween, []int64{3, 4, 5}) {
		t.Fatal("wrong change window")
	}
	all.Items[2].SchemaChangedBetween[0] = 999
	if all.Items[3].SchemaChangedBetween[1] != 5 || all.Items[5].SchemaChangedBetween[2] != 5 {
		t.Fatal("aliased change lists")
	}
}

func ptrID(id int64) *int64 { return &id }

func TestStatementReuseAfterFailure(t *testing.T) {
	s := openSnapshot(t, testSnapshot(t, func(db *sql.DB) {
		if _, err := db.Exec(`UPDATE deployments SET duration_s='invalid' WHERE id=2;
                UPDATE deployments SET started_at=NULL;
                UPDATE apps SET source=NULL WHERE id=2`); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	for range 2 {
		if _, err := s.GetDeployment(ctx, 2); !errors.Is(err, ErrRead) {
			t.Fatal("bad duration accepted")
		}
		good, err := s.GetDeployment(ctx, 1)
		if err != nil || good.ID != 1 {
			t.Fatalf("reused deployment query: %+v %v", good, err)
		}
		apps, err := s.ListApps(ctx, AppFilter{})
		if err != nil || apps.Total != 2 {
			t.Fatal(err)
		}
		for _, app := range apps.Apps {
			detail, err := s.GetApp(ctx, app.Domain)
			if err != nil || !reflect.DeepEqual(app, detail) {
				t.Fatalf("reused app query: %+v %v", detail, err)
			}
		}
		if apps.Apps[0].LastDeployment == nil || apps.Apps[0].LastDeployment.ID != 3 {
			t.Fatal("null timestamps must tie by descending ID")
		}
	}
}
