-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- JOBS_SCHEMA_SQL from core/store.py at 7dc982b8. Synthetic rows follow.

-- Background jobs queued from the panel
CREATE TABLE IF NOT EXISTS jobs (
    id TEXT PRIMARY KEY,
    type TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('pending', 'running', 'completed', 'failed', 'cancelled')),
    progress INTEGER NOT NULL DEFAULT 0,
    total_steps INTEGER NOT NULL DEFAULT 100,
    domain TEXT,
    error TEXT,
    result_json TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    started_at TEXT,
    finished_at TEXT,
    log_path TEXT,
    actor TEXT
);

CREATE INDEX IF NOT EXISTS idx_jobs_status ON jobs(status);
CREATE INDEX IF NOT EXISTS idx_jobs_domain ON jobs(domain);
CREATE INDEX IF NOT EXISTS idx_jobs_created ON jobs(created_at DESC);

INSERT INTO jobs (id,type,name,status,progress,domain,created_at,started_at,finished_at,result_json)
VALUES
('deadcafe','deploy','private-marker','completed',100,'removed.example.test',
 '2026-01-02T12:00:00Z','2026-01-02T12:00:01.123+05:30','2026-01-02T12:00:02Z',
 '{"deployment_id":17,"private":"private-marker"}'),
('f00d','app_exec','private-marker','running',20,'app.example.test',
 '2026-01-03T00:00:00Z','2026-01-03T00:00:01Z',NULL,'{"output":"private-marker"}'),
('a1','self_update','private-marker','pending',0,NULL,
 '2026-01-03T00:00:00Z',NULL,NULL,NULL),
('b2','backup','private-marker','failed',45,'app.example.test',
 '2026-01-05T00:00:00Z',NULL,NULL,'private-marker'),
('c3','update','private-marker','cancelled',0,'static.example.test',
 '2026-01-05T00:00:00Z',NULL,NULL,NULL);
UPDATE jobs SET log_path='/private-marker', actor='private-marker',
 description='private-marker', error='private-marker';
