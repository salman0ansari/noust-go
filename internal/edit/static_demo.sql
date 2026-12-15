-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A fresh V2 synthetic seed, never an upgrade to any earlier database.
PRAGMA application_id = 0x4e444d32;
CREATE TABLE demo_static_v2 (id INTEGER PRIMARY KEY CHECK(id=1));
INSERT INTO demo_static_v2 VALUES(1);
CREATE TABLE demo_binding (
    id INTEGER PRIMARY KEY CHECK(id=1),
    identity TEXT NOT NULL,
    parent_sha TEXT NOT NULL DEFAULT '' CHECK(length(parent_sha) IN (0,64))
);
CREATE TABLE schema_version (version INTEGER PRIMARY KEY CHECK(version=18));
INSERT INTO schema_version VALUES(18);

-- Only inert metadata. No external pointer, executable, listener, secret,
-- health probe or deployment can be assigned to one of these records.
CREATE TABLE apps (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain TEXT NOT NULL UNIQUE,
    app_type TEXT NOT NULL CHECK(app_type='static'),
    app_path TEXT NOT NULL CHECK(app_path=''),
    source TEXT NOT NULL CHECK(source=''),
    branch TEXT CHECK(branch IS NULL),
    follow_tags TEXT CHECK(follow_tags IS NULL),
    port INTEGER CHECK(port IS NULL),
    layout TEXT NOT NULL CHECK(layout='inplace'),
    keep_releases INTEGER NOT NULL CHECK(keep_releases=5),
    memory_max_mb INTEGER CHECK(memory_max_mb IS NULL),
    cpu_quota_percent INTEGER CHECK(cpu_quota_percent IS NULL),
    tasks_max INTEGER CHECK(tasks_max IS NULL),
    health_path TEXT CHECK(health_path IS NULL),
    health_expect TEXT CHECK(health_expect IS NULL),
    health_timeout INTEGER CHECK(health_timeout IS NULL),
    webhook_secret TEXT CHECK(webhook_secret IS NULL),
    zero_downtime INTEGER NOT NULL CHECK(zero_downtime=0),
    active_color TEXT CHECK(active_color IS NULL),
    preview_parent TEXT CHECK(preview_parent IS NULL),
    backup_before_update INTEGER NOT NULL CHECK(backup_before_update=1),
    is_static INTEGER NOT NULL CHECK(is_static=1),
    project_id INTEGER NOT NULL REFERENCES projects(id),
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL CHECK(updated_at=created_at),
    status TEXT NOT NULL CHECK(status='unknown'),
    deployed_at TEXT CHECK(deployed_at IS NULL),
    ssl_enabled INTEGER NOT NULL CHECK(ssl_enabled=0)
);
CREATE TABLE domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL UNIQUE REFERENCES apps(id),
    domain TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK(kind='primary'),
    created_at TEXT NOT NULL,
    port INTEGER CHECK(port IS NULL),
    enabled INTEGER NOT NULL CHECK(enabled=1),
    certificate TEXT NOT NULL CHECK(certificate='shared')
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
