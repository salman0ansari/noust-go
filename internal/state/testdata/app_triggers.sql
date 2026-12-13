-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic v18 fixture: stored fields from schema_v12 and schema_v14.
CREATE TABLE app_source (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    submodules INTEGER NOT NULL DEFAULT 1,
    lfs TEXT NOT NULL DEFAULT 'auto',
    shallow INTEGER NOT NULL DEFAULT 1,
    watch_paths TEXT NOT NULL DEFAULT '[]',
    skip_markers INTEGER NOT NULL DEFAULT 1,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE update_schedules (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    calendar TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    backup_first INTEGER NOT NULL DEFAULT 1,
    only_if_new INTEGER NOT NULL DEFAULT 1,
    created_by TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_run_at TEXT,
    last_outcome TEXT,
    last_detail TEXT,
    last_deployment_id INTEGER
);
CREATE TABLE webhook_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    received_at TEXT NOT NULL,
    provider TEXT,
    event TEXT,
    outcome TEXT NOT NULL,
    branch TEXT,
    detail TEXT,
    job_id TEXT,
    delivery_id TEXT,
    count INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX idx_webhook_deliveries_app ON webhook_deliveries(app_id,id);
INSERT INTO app_source VALUES (2,0,'on',0,'["not-public/**","!docs/**"]',0,'not-public','2026-10-01T10:00:00');
INSERT INTO update_schedules VALUES
  (2,'Sun *-*-* 03:00:00',0,1,0,'not-public','2026-10-01T10:00:00','2026-10-01T10:00:00',
   '2026-11-02T03:00:00+00:00','updated','not-public',1);
INSERT INTO webhook_deliveries VALUES
  (1,2,'2026-11-03T12:30:00.123456+05:30','github','push','deploy_started',
   'not-public','not-public','not-public','not-public',1),
  (2,2,'2026-11-01T00:00:00Z',NULL,NULL,'bad_signature',NULL,'not-public',NULL,NULL,17),
  (3,1,'2026-11-01T01:00:00Z','gitea','ping','ping',NULL,NULL,NULL,NULL,1);
