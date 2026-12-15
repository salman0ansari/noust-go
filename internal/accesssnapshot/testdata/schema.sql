-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Selected tables from Noust 7dc982b8e1c8e5a472e2a0d538187e491637cc4e.
-- Fixture marker, not an installation. No identity secrets are populated.
PRAGMA application_id = 0x4e413433;

CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (datetime('now'))
);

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

CREATE TABLE IF NOT EXISTS services (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER,
    name TEXT NOT NULL UNIQUE,
    unit_file TEXT NOT NULL,
    working_directory TEXT NOT NULL,
    command TEXT NOT NULL,
    user TEXT NOT NULL DEFAULT 'www-data',
    "group" TEXT NOT NULL DEFAULT 'www-data',
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'inactive',
    port INTEGER,
    environment TEXT DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL CHECK (role IN ('viewer', 'operator', 'admin', 'security', 'auditor')),
    status TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'disabled', 'locked', 'invited')),
    person_ref TEXT,
    password_hash TEXT,
    password_changed_at REAL,
    totp_secret TEXT,
    totp_pending_secret TEXT,
    totp_last_steps TEXT NOT NULL DEFAULT '{}',
    backup_codes TEXT NOT NULL DEFAULT '[]',
    last_login_at REAL,
    last_login_ip TEXT,
    failures_since_login INTEGER NOT NULL DEFAULT 0,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_failed_at REAL,
    last_failed_ip TEXT,
    locked_until REAL,
    locked_reason TEXT,
    notice_version TEXT,
    notice_accepted_at REAL,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    disabled_at REAL,
    disabled_reason TEXT
);

CREATE TABLE IF NOT EXISTS teams (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT
);

CREATE TABLE IF NOT EXISTS team_members (
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'operator', 'viewer')),
    created_at REAL NOT NULL,
    created_by TEXT,
    PRIMARY KEY (team_id, account_id)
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

CREATE TABLE IF NOT EXISTS access_bindings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    scope_kind TEXT NOT NULL CHECK (scope_kind IN ('instance', 'team', 'project', 'environment')),
    scope_id INTEGER NOT NULL DEFAULT 0,
    role TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (account_id, scope_kind, scope_id)
);

CREATE TABLE IF NOT EXISTS roles (
    name TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('seeded', 'custom', 'protected')),
    label TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    permissions TEXT NOT NULL DEFAULT '[]',
    edited INTEGER NOT NULL DEFAULT 0,
    base TEXT NOT NULL DEFAULT '[]',
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);

CREATE TABLE IF NOT EXISTS account_roles (
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    created_at REAL NOT NULL,
    created_by TEXT,
    PRIMARY KEY (account_id, role)
);

ALTER TABLE apps ADD COLUMN compose_project TEXT;
ALTER TABLE apps ADD COLUMN site_name TEXT;
ALTER TABLE apps ADD COLUMN follow_tags TEXT;
ALTER TABLE apps ADD COLUMN backup_before_update INTEGER NOT NULL DEFAULT 1;
ALTER TABLE apps ADD COLUMN identity TEXT;
ALTER TABLE apps ADD COLUMN project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT;
ALTER TABLE apps ADD COLUMN environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT;
ALTER TABLE accounts ADD COLUMN email TEXT;
