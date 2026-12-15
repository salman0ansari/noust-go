-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Isolated Go reader test only, not a migration or an editor demo schema.
-- Owner tables come from the sibling projectshape test fixtures.
CREATE TABLE schema_version(version INTEGER PRIMARY KEY);
INSERT INTO schema_version VALUES(18);
CREATE TABLE apps (
    id INTEGER PRIMARY KEY AUTOINCREMENT, domain TEXT NOT NULL UNIQUE,
    app_type TEXT NOT NULL, app_path TEXT NOT NULL, source TEXT, branch TEXT,
    follow_tags TEXT, port INTEGER, layout TEXT NOT NULL, keep_releases INTEGER NOT NULL,
    memory_max_mb INTEGER, cpu_quota_percent INTEGER, tasks_max INTEGER,
    health_path TEXT, health_expect TEXT, health_timeout INTEGER,
    webhook_secret TEXT CHECK(webhook_secret IS NULL), zero_downtime INTEGER NOT NULL,
    active_color TEXT, preview_parent TEXT, backup_before_update INTEGER NOT NULL,
    is_static INTEGER NOT NULL, project_id INTEGER NOT NULL REFERENCES projects(id),
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    created_at TEXT NOT NULL, updated_at TEXT NOT NULL, status TEXT NOT NULL,
    deployed_at TEXT, ssl_enabled INTEGER NOT NULL
);
CREATE TABLE domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    domain TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK(kind IN ('primary','alias','redirect')),
    created_at TEXT, port INTEGER, enabled INTEGER NOT NULL DEFAULT 1,
    certificate TEXT NOT NULL DEFAULT 'shared'
);
CREATE UNIQUE INDEX idx_domains_one_primary ON domains(app_id) WHERE kind='primary';
CREATE TABLE services(id INTEGER PRIMARY KEY,app_id INTEGER,name TEXT,user TEXT,CHECK(0));
CREATE TABLE app_tags(app_id INTEGER,tag TEXT,CHECK(0));
CREATE TABLE deployments (
    id INTEGER PRIMARY KEY, domain TEXT, status TEXT, triggered_by TEXT,
    git_commit TEXT, git_branch TEXT, started_at TEXT, finished_at TEXT,
    duration_s REAL, log_path TEXT, job_id TEXT, release_id TEXT,
    schema_changed INTEGER, cancelled_at TEXT, certificate_state TEXT,
    snapshot_backup TEXT, CHECK(0)
);
