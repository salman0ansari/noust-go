-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic subset of the Python v18 schema. Only for isolated test databases.
CREATE TABLE schema_version (version INTEGER PRIMARY KEY);
INSERT INTO schema_version VALUES (17), (18);
CREATE TABLE teams (id INTEGER PRIMARY KEY, slug TEXT,
  name TEXT NOT NULL DEFAULT 'Demo', created_at REAL NOT NULL DEFAULT 123, created_by TEXT);
CREATE TABLE projects (id INTEGER PRIMARY KEY, team_id INTEGER, slug TEXT,
  name TEXT NOT NULL DEFAULT 'Demo', created_at REAL NOT NULL DEFAULT 123, created_by TEXT);
CREATE TABLE environments (id INTEGER PRIMARY KEY, project_id INTEGER, slug TEXT,
  name TEXT NOT NULL DEFAULT 'Demo', created_at REAL NOT NULL DEFAULT 123, created_by TEXT);
CREATE TABLE apps (
  id INTEGER PRIMARY KEY, domain TEXT UNIQUE, app_type TEXT, app_path TEXT,
  source TEXT, branch TEXT, follow_tags TEXT, port INTEGER, layout TEXT DEFAULT 'inplace',
  keep_releases INTEGER DEFAULT 3, memory_max_mb INTEGER, cpu_quota_percent INTEGER,
  tasks_max INTEGER, health_path TEXT, health_expect TEXT, health_timeout INTEGER,
  webhook_secret TEXT, zero_downtime INTEGER DEFAULT 0, active_color TEXT,
  preview_parent TEXT, backup_before_update INTEGER DEFAULT 1, is_static INTEGER DEFAULT 0,
  project_id INTEGER, environment_id INTEGER, created_at TEXT, env_vars TEXT,
  status TEXT DEFAULT 'unknown', deployed_at TEXT, ssl_enabled INTEGER DEFAULT 1
);
CREATE TABLE services (id INTEGER PRIMARY KEY, app_id INTEGER, name TEXT, user TEXT,
  command TEXT, environment TEXT);
CREATE TABLE app_tags (app_id INTEGER, tag TEXT, PRIMARY KEY(app_id,tag));
CREATE TABLE deployments (
  id INTEGER PRIMARY KEY, domain TEXT, status TEXT, triggered_by TEXT,
  git_commit TEXT, git_branch TEXT, started_at TEXT, finished_at TEXT, duration_s REAL,
  log_path TEXT, job_id TEXT, release_id TEXT, schema_changed INTEGER DEFAULT 0,
  cancelled_at TEXT, certificate_state TEXT, error TEXT, certificate_output TEXT,
  commit_message TEXT, warnings TEXT, hooks TEXT, snapshot_backup TEXT, cancelled_by TEXT
);
CREATE INDEX idx_deployments_domain_started ON deployments(domain, started_at DESC);
INSERT INTO teams (id, slug) VALUES (1, 'demo');
INSERT INTO projects (id, team_id, slug) VALUES (1, 1, 'shop');
INSERT INTO environments (id, project_id, slug) VALUES (1, 1, 'production');
INSERT INTO apps (id, domain, app_type, app_path, source, is_static, created_at) VALUES
  (1, 'static.example.test', 'static', '/srv/static', 'https://git.example.test/static.git',
   1, '2026-01-01T00:00:00');
INSERT INTO apps (id, domain, app_type, app_path, port, zero_downtime, active_color,
  project_id, environment_id, created_at) VALUES
  (2, 'app.example.test', 'python', '/srv/app', 9050, 1, 'green', 1, 1, '2026-01-02T00:00:00');
INSERT INTO services (app_id, name, user) VALUES (2, 'app.service', 'www-data');
INSERT INTO app_tags VALUES (2, 'web'), (2, 'live');
INSERT INTO deployments (id,domain,status,triggered_by,started_at,finished_at,schema_changed) VALUES
  (1,'app.example.test','success','cli','2026-01-01T00:00:00Z','2026-01-01T00:00:01Z',0),
  (2,'static.example.test','success','webhook','2026-01-02T00:00:00Z','2026-01-02T00:00:01Z',0),
  (3,'app.example.test','running','panel','2026-01-03T00:00:00Z',NULL,1);
