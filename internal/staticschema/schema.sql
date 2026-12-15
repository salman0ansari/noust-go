-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Noust 7dc982b8e1c8e5a472e2a0d538187e491637cc4e, fresh static metadata projection.
CREATE TABLE IF NOT EXISTS apps (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain TEXT NOT NULL UNIQUE,
    app_type TEXT NOT NULL DEFAULT 'unknown',
    source TEXT,
    branch TEXT,
    port INTEGER,
    app_path TEXT NOT NULL,
    webserver TEXT NOT NULL DEFAULT 'nginx',
    ssl_enabled INTEGER NOT NULL DEFAULT 1,
    ssl_certificate TEXT,
    ssl_key TEXT,
    status TEXT NOT NULL DEFAULT 'unknown',
    is_static INTEGER NOT NULL DEFAULT 0,
    env_vars TEXT DEFAULT '{}',
    -- Schema v3: per-application webhook secret; NULL means webhooks are
    -- disabled. Stored in clear on purpose: see set_webhook_secret. The
    -- v2-to-v3 migration adds this same column with ALTER TABLE.
    webhook_secret TEXT,
    -- Schema v5: the release layout columns, from APPS_V5_COLUMNS.
    layout TEXT NOT NULL DEFAULT 'inplace',
    keep_releases INTEGER NOT NULL DEFAULT 5,
    persistent_paths TEXT NOT NULL DEFAULT '[]',
    memory_max_mb INTEGER,
    cpu_quota_percent INTEGER,
    tasks_max INTEGER,
    -- Schema v9: the health check columns, from APPS_V9_COLUMNS.
    health_path TEXT,
    health_expect TEXT,
    health_timeout INTEGER,
    -- Schema v10: from APPS_V10_COLUMNS.
    zero_downtime INTEGER NOT NULL DEFAULT 0,
    active_color TEXT,
    drain_seconds INTEGER,
    env_secret_marks TEXT,
    github_installation_id INTEGER,
    preview_parent TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    deployed_at TEXT
);

CREATE TABLE IF NOT EXISTS sites (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER,
    domain TEXT NOT NULL UNIQUE,
    webserver TEXT NOT NULL DEFAULT 'nginx',
    config_path TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    is_static INTEGER NOT NULL DEFAULT 0,
    document_root TEXT,
    proxy_port INTEGER,
    ssl_enabled INTEGER NOT NULL DEFAULT 0,
    ssl_certificate TEXT,
    ssl_key TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_apps_domain ON apps(domain);

CREATE INDEX IF NOT EXISTS idx_apps_status ON apps(status);

CREATE INDEX IF NOT EXISTS idx_sites_domain ON sites(domain);

CREATE INDEX IF NOT EXISTS idx_sites_app_id ON sites(app_id);

CREATE TABLE IF NOT EXISTS deployments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'success', 'failed', 'rolled_back')),
    triggered_by TEXT NOT NULL CHECK (triggered_by IN ('panel', 'cli', 'webhook')),
    git_commit TEXT,
    git_branch TEXT,
    started_at TEXT NOT NULL,
    finished_at TEXT,
    duration_s REAL,
    log_path TEXT,
    error TEXT,
    -- Schema v8: what started this deployment and what it built, so the
    -- console can link a job to its deployment and a deployment to its
    -- release without guessing from timing. No foreign keys, for the same
    -- reason there is none to apps: a job or a release row does not outlive
    -- this history, and the history must not either.
    job_id TEXT,
    release_id TEXT,
    commit_message TEXT,
    -- Schema v9: the backup that holds exactly what this deployment
    -- produced. Set by the next in-place update when it takes its
    -- pre-deploy backup; NULL until then, and for every older row.
    snapshot_backup TEXT
);

CREATE INDEX IF NOT EXISTS idx_deployments_domain_started
    ON deployments(domain, started_at DESC);

CREATE TABLE IF NOT EXISTS releases (
    id TEXT NOT NULL,
    app_id INTEGER NOT NULL,
    git_commit TEXT,
    created_at TEXT NOT NULL,
    activated_at TEXT,
    status TEXT NOT NULL CHECK (status IN ('built', 'active', 'superseded', 'failed', 'rolled_back')),
    path TEXT NOT NULL,
    PRIMARY KEY (app_id, id),
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_releases_app_created ON releases(app_id, created_at DESC);

CREATE TABLE IF NOT EXISTS domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    domain TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('primary', 'alias', 'redirect')),
    created_at TEXT
);

CREATE INDEX IF NOT EXISTS idx_domains_app_id ON domains(app_id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_domains_one_primary
    ON domains(app_id) WHERE kind = 'primary';

ALTER TABLE deployments ADD COLUMN schema_changed INTEGER NOT NULL DEFAULT 0;

ALTER TABLE deployments ADD COLUMN hooks TEXT;

ALTER TABLE deployments ADD COLUMN warnings TEXT;

ALTER TABLE apps ADD COLUMN compose_project TEXT;

ALTER TABLE apps ADD COLUMN site_name TEXT;

ALTER TABLE apps ADD COLUMN follow_tags TEXT;

ALTER TABLE apps ADD COLUMN backup_before_update INTEGER NOT NULL DEFAULT 1;

ALTER TABLE apps ADD COLUMN identity TEXT;

ALTER TABLE apps ADD COLUMN project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE apps ADD COLUMN environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE sites ADD COLUMN project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE sites ADD COLUMN environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE deployments ADD COLUMN cancelled_at TEXT;

ALTER TABLE deployments ADD COLUMN cancelled_by TEXT;

ALTER TABLE domains ADD COLUMN port INTEGER;

ALTER TABLE domains ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;

ALTER TABLE domains ADD COLUMN certificate TEXT NOT NULL DEFAULT 'shared';

ALTER TABLE deployments ADD COLUMN certificate_state TEXT;

ALTER TABLE deployments ADD COLUMN certificate_output TEXT;

CREATE TRIGGER IF NOT EXISTS trg_apps_environment_insert
BEFORE INSERT ON apps
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;

CREATE TRIGGER IF NOT EXISTS trg_apps_environment_update
BEFORE UPDATE OF project_id, environment_id ON apps
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;

CREATE TRIGGER IF NOT EXISTS trg_sites_environment_insert
BEFORE INSERT ON sites
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;

CREATE TRIGGER IF NOT EXISTS trg_sites_environment_update
BEFORE UPDATE OF project_id, environment_id ON sites
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
