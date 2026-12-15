-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic overlay on snapshot.sql. This table and index use the v18 DDL.
CREATE TABLE IF NOT EXISTS restore_drills (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_domain TEXT NOT NULL,
    backup_id TEXT,
    trigger TEXT NOT NULL,
    ok INTEGER NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    report TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_restore_drills_app ON restore_drills(app_domain, id DESC);

INSERT INTO apps(domain,app_type,app_path,project_id,environment_id) VALUES
    ('other.example.test','static','',1,1),
    ('idle.example.test','static','',1,1);

-- Deliberately scrambled timestamps. The report and backup_id are opaque
-- canaries, not input to the Go projection or evidence of a real backup.
INSERT INTO restore_drills(id,app_domain,backup_id,trigger,ok,started_at,finished_at,report) VALUES
    (1,'app.example.test','PRIVATE-backup','manual',1,
     '2026-01-08T00:00:00+00:00','2026-01-08T00:00:06+00:00','PRIVATE-report'),
    (2,'app.example.test',NULL,'schedule',0,
     '2026-01-02T10:00:08+00:00','2026-01-02T10:00:07+00:00','PRIVATE-report'),
    (3,'other.example.test',NULL,'manual',0,
     '2026-01-02T10:00:10+00:00','2026-01-02T10:00:10+00:00','PRIVATE-report'),
    (4,'app.example.test','PRIVATE-backup','schedule',1,
     '2026-01-03T02:59:58+00:00','2026-01-03T03:00:05+00:00','PRIVATE-report'),
    (5,'app.example.test',NULL,'manual',0,
     '2026-01-03T03:01:00+00:00','2026-01-03T03:01:01+00:00','PRIVATE-report');
