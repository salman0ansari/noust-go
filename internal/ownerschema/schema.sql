-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- From Noust 7dc982b8e1c8e5a472e2a0d538187e491637cc4e, fresh schema projection only.
CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (datetime('now'))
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

CREATE INDEX IF NOT EXISTS idx_accounts_person_ref ON accounts(person_ref);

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

CREATE INDEX IF NOT EXISTS idx_team_members_account ON team_members(account_id);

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

CREATE TABLE IF NOT EXISTS account_active_team (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS custom_roles (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    permissions TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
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

CREATE INDEX IF NOT EXISTS idx_access_bindings_account ON access_bindings(account_id);

CREATE INDEX IF NOT EXISTS idx_access_bindings_scope ON access_bindings(scope_kind, scope_id);

ALTER TABLE accounts ADD COLUMN email TEXT;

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

CREATE INDEX IF NOT EXISTS idx_account_roles_role ON account_roles(role);
