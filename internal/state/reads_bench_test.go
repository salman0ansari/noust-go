// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"context"
	"database/sql"
	"testing"
)

// Use the same synthetic 12-site / 36-deployment shape as bench/seed.py,
// plus a crowded history with 20,000 attempts in a single second. This
// measures the store only, not HTTP, JSON encoding or authentication.
func BenchmarkSnapshotReads(b *testing.B) {
	for _, size := range []struct {
		name         string
		apps, perApp int
	}{{"Console", 12, 3}, {"ManyApps", 1000, 3}, {"TiedHistory", 1, 20000}} {
		b.Run(size.name, func(b *testing.B) {
			path := testSnapshot(b, func(db *sql.DB) {
				if _, err := db.Exec(`DELETE FROM apps; DELETE FROM services; DELETE FROM app_tags; DELETE FROM deployments;`); err != nil {
					b.Fatal(err)
				}
				if _, err := db.Exec(`WITH RECURSIVE seq(n) AS (
                    VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?1
                )
                INSERT INTO apps(id,domain,app_type,app_path,source,is_static,branch,created_at)
                SELECT n, printf('site%02d.example.test',n),'static',printf('/srv/example/site%02d.example.test',n),
                    printf('https://git.example.test/site%02d.example.test.git',n),1,'main','2026-01-01T00:00:00+00:00'
                FROM seq`, size.apps); err != nil {
					b.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO app_tags SELECT id,'static' FROM apps;
                    INSERT INTO app_tags SELECT id,CASE id%2 WHEN 1 THEN 'blue' ELSE 'green' END FROM apps;`); err != nil {
					b.Fatal(err)
				}
				if _, err := db.Exec(`WITH RECURSIVE seq(n) AS (
                    VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?1
                )
                INSERT INTO deployments(domain,status,triggered_by,started_at,finished_at,duration_s,git_commit,git_branch,schema_changed)
                SELECT a.domain,'success',CASE n%3 WHEN 1 THEN 'cli' WHEN 2 THEN 'panel' ELSE 'webhook' END,
                       '2026-01-02T00:00:00+00:00','2026-01-02T00:00:05+00:00',5,
                       printf('%040x',a.id*100+n),'main',n%10=0
                FROM apps a CROSS JOIN seq ORDER BY a.id,n`, size.perApp); err != nil {
					b.Fatal(err)
				}
			})
			s := openSnapshot(b, path)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const domain = "site01.example.test"
			b.Run("ListApps", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					list, err := s.ListApps(ctx, AppFilter{})
					if err != nil || list.Total != size.apps {
						b.Fatalf("inventory: %d %v", list.Total, err)
					}
				}
			})
			b.Run("ListTagGroups", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					groups, err := s.ListTagGroups(ctx)
					if err != nil || len(groups) != min(3, size.apps+1) {
						b.Fatalf("groups: %d %v", len(groups), err)
					}
				}
			})
			b.Run("GetAppTags", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					_, tags, err := s.GetAppTags(ctx, domain)
					if err != nil || len(tags) != 2 {
						b.Fatalf("tags: %d %v", len(tags), err)
					}
				}
			})
			b.Run("GetApp", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					a, err := s.GetApp(ctx, domain)
					if err != nil || len(a.Tags) != 2 || a.LastDeployment == nil || a.LastDeployment.ID != int64(size.perApp) {
						b.Fatalf("detail: %v", err)
					}
				}
			})
			b.Run("ListDeployments", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					history, err := s.ListDeployments(ctx, DeploymentFilter{})
					if err != nil || history.Total != size.apps*size.perApp || len(history.Items) != min(DefaultPageLimit, history.Total) {
						b.Fatalf("history: %d %v", history.Total, err)
					}
				}
			})
			b.Run("GetDeployment", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					d, err := s.GetDeployment(ctx, 2)
					if err != nil || d.ID != 2 {
						b.Fatalf("deployment: %v", err)
					}
				}
			})
			b.Run("Recent", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					history, err := s.ListRecentDeployments(ctx, domain)
					if err != nil || len(history) != min(200, size.perApp) {
						b.Fatalf("webhooks: %d %v", len(history), err)
					}
				}
			})
		})
	}
}
