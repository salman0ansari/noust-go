-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Disposable organization exercises only, not a complete server schema.
-- The marker identifies the three private directories, never a user path.
PRAGMA application_id = 0x4e444d31;
CREATE TABLE demo_binding (
    id INTEGER PRIMARY KEY CHECK(id=1),
    identity TEXT NOT NULL,
    parent_sha TEXT NOT NULL DEFAULT '' CHECK(length(parent_sha) IN (0,64))
);
CREATE TABLE schema_version (version INTEGER PRIMARY KEY CHECK(version=18));
INSERT INTO schema_version VALUES(18);

-- The inventory reader checks these columns even when there are no apps.
-- No resource records can be added to the demo. There are deliberately no
-- accounts, grants, memberships, jobs, variable stores or service settings.
CREATE TABLE apps (
    id INTEGER PRIMARY KEY, domain TEXT, app_type TEXT, app_path TEXT,
    source TEXT, branch TEXT, follow_tags TEXT, port INTEGER, layout TEXT,
    keep_releases INTEGER, memory_max_mb INTEGER, cpu_quota_percent INTEGER,
    tasks_max INTEGER, health_path TEXT, health_expect TEXT, health_timeout INTEGER,
    webhook_secret TEXT, zero_downtime INTEGER, active_color TEXT,
    preview_parent TEXT, backup_before_update INTEGER, is_static INTEGER,
    project_id INTEGER, environment_id INTEGER, created_at TEXT, status TEXT, deployed_at TEXT,
    ssl_enabled INTEGER, CHECK(0)
);
CREATE TABLE services (id INTEGER PRIMARY KEY, app_id INTEGER, name TEXT, user TEXT, CHECK(0));
CREATE TABLE app_tags (app_id INTEGER, tag TEXT, created_at TEXT, CHECK(0));
CREATE TABLE deployments (
    id INTEGER PRIMARY KEY, domain TEXT, status TEXT, triggered_by TEXT,
    git_commit TEXT, git_branch TEXT, started_at TEXT, finished_at TEXT,
    duration_s REAL, log_path TEXT, job_id TEXT, release_id TEXT,
    schema_changed INTEGER, cancelled_at TEXT, certificate_state TEXT,
    snapshot_backup TEXT, CHECK(0)
);

-- Teams, projects and environments use the exact Noust owner-table DDL.
CREATE TABLE IF NOT EXISTS teams (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT
);
CREATE TABLE IF NOT EXISTS projects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (team_id, slug)
);
CREATE TABLE IF NOT EXISTS environments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (project_id, slug)
);
INSERT INTO teams VALUES (1,'default','Default',100.25,NULL),(2,'east','East',101.5,NULL);
INSERT INTO projects VALUES
  (10,1,'default','Root',110,NULL),
  (11,1,'shop','Main Shop',111,NULL),
  (12,2,'shop','East Shop',112,NULL);
INSERT INTO environments VALUES
  (20,10,'production','Root Production',120,NULL),
  (21,11,'production','Main Production',121,NULL),
  (22,12,'production','East Production',122,NULL);
