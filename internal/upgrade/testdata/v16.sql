-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Empty synthetic Noust v16 structural fixture (7dc982b8e1c8e5a472e2a0d538187e491637cc4e).
-- Includes team guards; no users, host settings, credentials or application rows.

CREATE TABLE schema_version (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE apps (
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
, compose_project TEXT, site_name TEXT, follow_tags TEXT, backup_before_update INTEGER NOT NULL DEFAULT 1, identity TEXT, project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT, environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT);
CREATE TABLE sites (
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
    updated_at TEXT NOT NULL DEFAULT (datetime('now')), project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT, environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT,
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);
CREATE TABLE services (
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
CREATE TABLE databases (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER,
    name TEXT NOT NULL,
    engine TEXT NOT NULL,
    host TEXT NOT NULL DEFAULT 'localhost',
    port INTEGER,
    username TEXT,
    encoding TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')), project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT, environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT,
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE SET NULL,
    UNIQUE(name, engine)
);
CREATE TABLE database_users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    database_id INTEGER,
    username TEXT NOT NULL,
    engine TEXT NOT NULL,
    host TEXT NOT NULL DEFAULT 'localhost',
    privileges TEXT NOT NULL DEFAULT 'ALL',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (database_id) REFERENCES databases(id) ON DELETE CASCADE,
    UNIQUE(username, engine, host)
);
CREATE INDEX idx_apps_domain ON apps(domain);
CREATE INDEX idx_apps_status ON apps(status);
CREATE INDEX idx_sites_domain ON sites(domain);
CREATE INDEX idx_sites_app_id ON sites(app_id);
CREATE INDEX idx_services_app_id ON services(app_id);
CREATE INDEX idx_services_name ON services(name);
CREATE INDEX idx_databases_engine ON databases(engine);
CREATE INDEX idx_databases_app_id ON databases(app_id);
CREATE TABLE deployments (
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
, schema_changed INTEGER NOT NULL DEFAULT 0, hooks TEXT, warnings TEXT, cancelled_at TEXT, cancelled_by TEXT, certificate_state TEXT, certificate_output TEXT);
CREATE INDEX idx_deployments_domain_started
    ON deployments(domain, started_at DESC);
CREATE TABLE jobs (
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
, unit TEXT);
CREATE INDEX idx_jobs_status ON jobs(status);
CREATE INDEX idx_jobs_domain ON jobs(domain);
CREATE INDEX idx_jobs_created ON jobs(created_at DESC);
CREATE TABLE releases (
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
CREATE INDEX idx_releases_app_created ON releases(app_id, created_at DESC);
CREATE TABLE domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    domain TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('primary', 'alias', 'redirect')),
    created_at TEXT
, port INTEGER, enabled INTEGER NOT NULL DEFAULT 1, certificate TEXT NOT NULL DEFAULT 'shared');
CREATE INDEX idx_domains_app_id ON domains(app_id);
CREATE UNIQUE INDEX idx_domains_one_primary
    ON domains(app_id) WHERE kind = 'primary';
CREATE TABLE preview_settings (
    app_domain TEXT PRIMARY KEY,
    base_domain TEXT NOT NULL,
    max_previews INTEGER NOT NULL DEFAULT 3,
    ttl_hours INTEGER NOT NULL DEFAULT 168,
    allow_bots INTEGER NOT NULL DEFAULT 0,
    exclude_env TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE previews (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    parent_domain TEXT NOT NULL,
    domain TEXT NOT NULL UNIQUE,
    number INTEGER NOT NULL,
    branch TEXT NOT NULL,
    head_sha TEXT,
    provider TEXT NOT NULL,
    repository TEXT,
    comment_ref TEXT,
    status TEXT NOT NULL DEFAULT 'pending',
    error TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    UNIQUE(parent_domain, number)
);
CREATE INDEX idx_previews_parent ON previews(parent_domain);
CREATE TABLE backup_destinations (
    name TEXT PRIMARY KEY,
    backend TEXT NOT NULL,
    settings TEXT NOT NULL DEFAULT '{}',
    encrypted INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE backup_schedules (
    app_domain TEXT PRIMARY KEY,
    schedule TEXT NOT NULL,
    include_databases INTEGER NOT NULL DEFAULT 1,
    retention_count INTEGER,
    retention_days INTEGER,
    destinations TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
, project_id INTEGER REFERENCES projects(id) ON DELETE RESTRICT, environment_id INTEGER REFERENCES environments(id) ON DELETE RESTRICT, retention_bytes INTEGER, remote_only INTEGER NOT NULL DEFAULT 0);
CREATE TABLE github_app (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    app_id INTEGER NOT NULL,
    slug TEXT NOT NULL,
    name TEXT,
    owner TEXT,
    html_url TEXT,
    client_id TEXT,
    created_at TEXT NOT NULL
);
CREATE TABLE github_installations (
    installation_id INTEGER PRIMARY KEY,
    account TEXT NOT NULL,
    account_type TEXT,
    repository_selection TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE nodes (
    name TEXT PRIMARY KEY,
    ssh_host TEXT NOT NULL,
    ssh_port INTEGER NOT NULL DEFAULT 22,
    ssh_user TEXT NOT NULL DEFAULT 'root',
    host_key TEXT NOT NULL,
    console_port INTEGER NOT NULL,
    version TEXT,
    status TEXT NOT NULL DEFAULT 'unknown' CHECK (status IN ('unknown', 'reachable', 'unreachable', 'refused')),
    last_seen TEXT,
    allow_shell INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
, access_level TEXT CHECK (access_level IS NULL OR access_level IN ('read', 'deploy', 'admin')), host_access INTEGER CHECK (host_access IS NULL OR host_access IN (0, 1)), access_read_at TEXT);
CREATE TABLE accounts (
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
, email TEXT);
CREATE INDEX idx_accounts_person_ref ON accounts(person_ref);
CREATE TABLE account_invitations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL UNIQUE,
    expires_at REAL NOT NULL,
    used_at REAL,
    created_at REAL NOT NULL,
    created_by TEXT
);
CREATE INDEX idx_account_invitations_account ON account_invitations(account_id);
CREATE TABLE account_sod_exceptions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_ref TEXT NOT NULL COLLATE NOCASE,
    reason TEXT NOT NULL,
    expires_at REAL NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    revoked_at REAL
);
CREATE TABLE account_passkeys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER REFERENCES accounts(id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL UNIQUE,
    user_handle BLOB NOT NULL,
    rp_id TEXT NOT NULL,
    public_key BLOB NOT NULL,
    alg INTEGER NOT NULL,
    sign_count INTEGER NOT NULL DEFAULT 0,
    backup_eligible INTEGER NOT NULL DEFAULT 0,
    backup_state INTEGER NOT NULL DEFAULT 0,
    transports TEXT NOT NULL DEFAULT '[]',
    aaguid TEXT,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    last_used_at REAL,
    last_used_ip TEXT,
    clone_warning_at REAL
);
CREATE INDEX idx_account_passkeys_account ON account_passkeys(account_id);
CREATE TABLE webauthn_spent (
    nonce BLOB PRIMARY KEY,
    expires_at REAL NOT NULL
);
CREATE TABLE approval_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    action TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('infrastructure', 'role_change')),
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    parameters TEXT NOT NULL DEFAULT '{}',
    fingerprint TEXT NOT NULL,
    reason TEXT,
    state TEXT NOT NULL DEFAULT 'requested'
        CHECK (state IN ('requested', 'approved', 'rejected', 'expired', 'executed')),
    requester_kind TEXT NOT NULL,
    requester_id TEXT,
    requester_name TEXT NOT NULL,
    requester_role TEXT,
    requester_person TEXT,
    -- The account behind the requester: itself, or an API token's owner.
    requester_account TEXT,
    created_at REAL NOT NULL,
    expires_at REAL NOT NULL,
    decided_at REAL,
    decider_kind TEXT,
    decider_id TEXT,
    decider_name TEXT,
    decider_role TEXT,
    decision_comment TEXT,
    execute_by REAL,
    executed_at REAL
);
CREATE INDEX idx_approval_requests_state ON approval_requests(state, expires_at);
CREATE TABLE server_power_actions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    action TEXT NOT NULL CHECK (action IN ('reboot', 'poweroff')),
    scheduled_for TEXT NOT NULL,
    requested_at TEXT NOT NULL,
    requested_by TEXT,
    message TEXT,
    boot_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'scheduled'
        CHECK (status IN ('scheduled', 'cancelled', 'completed', 'lost')),
    finished_at TEXT
);
CREATE INDEX idx_server_power_status ON server_power_actions(status);
CREATE TABLE server_accepted_risks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    check_id TEXT NOT NULL,
    reason TEXT NOT NULL,
    accepted_by TEXT NOT NULL,
    accepted_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked_at TEXT,
    revoked_by TEXT
);
CREATE INDEX idx_server_accepted_risks_check
    ON server_accepted_risks(check_id, revoked_at);
CREATE TABLE fleet_access (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    level TEXT NOT NULL CHECK (level IN ('read', 'deploy', 'admin')),
    host_access INTEGER NOT NULL DEFAULT 0 CHECK (host_access IN (0, 1)),
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE node_labels (
    node TEXT NOT NULL REFERENCES nodes(name) ON DELETE CASCADE,
    key TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (node, key)
);
CREATE TABLE fleet_jobs (
    job_id TEXT PRIMARY KEY,
    action TEXT NOT NULL,
    request TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'running'
        CHECK (status IN ('running', 'succeeded', 'failed', 'aborted', 'interrupted')),
    created_at TEXT NOT NULL,
    created_by TEXT,
    owner_pid INTEGER,
    finished_at TEXT,
    retry_of TEXT
);
CREATE INDEX idx_fleet_jobs_created ON fleet_jobs(created_at);
CREATE TABLE fleet_job_nodes (
    job_id TEXT NOT NULL REFERENCES fleet_jobs(job_id) ON DELETE CASCADE,
    node TEXT NOT NULL,
    position INTEGER NOT NULL,
    batch INTEGER NOT NULL,
    state TEXT NOT NULL,
    reason TEXT,
    step TEXT,
    node_jobs TEXT NOT NULL DEFAULT '[]',
    items TEXT NOT NULL DEFAULT '[]',
    error TEXT,
    output TEXT,
    started_at TEXT,
    ended_at TEXT,
    PRIMARY KEY (job_id, node)
);
CREATE TABLE node_expected_outages (
    node TEXT PRIMARY KEY REFERENCES nodes(name) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('reboot')),
    due_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    requested_by TEXT,
    requested_at TEXT NOT NULL
);
CREATE TABLE build_sandbox (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    mode TEXT NOT NULL DEFAULT 'legacy' CHECK (mode IN ('on', 'off', 'legacy')),
    network TEXT NOT NULL DEFAULT 'full' CHECK (network IN ('full', 'strict')),
    pty INTEGER NOT NULL DEFAULT 0,
    reason TEXT,
    changed_by TEXT,
    changed_at TEXT,
    tested_at TEXT,
    tested_commit TEXT,
    test_passed INTEGER,
    test_detail TEXT
, auto_trial_at TEXT);
CREATE TABLE compose_exceptions (
    domain TEXT PRIMARY KEY,
    reason TEXT NOT NULL,
    allowed_by TEXT NOT NULL,
    allowed_at TEXT NOT NULL
);
CREATE TABLE app_branch_pins (
    domain TEXT PRIMARY KEY,
    branch TEXT,
    pinned_at TEXT NOT NULL,
    pinned_by TEXT
);
CREATE TABLE database_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL,
    engine TEXT NOT NULL,
    db_name TEXT NOT NULL,
    username TEXT,
    env_var TEXT NOT NULL DEFAULT 'DATABASE_URL',
    extra_vars INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')), tls_mode TEXT,
    FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE,
    UNIQUE(app_id, engine, db_name)
);
CREATE INDEX idx_database_links_target ON database_links(engine, db_name);
CREATE TABLE database_accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    engine TEXT NOT NULL,
    username TEXT NOT NULL,
    host TEXT NOT NULL DEFAULT 'localhost',
    db_name TEXT,
    profile TEXT,
    password_changed_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(engine, username, host)
);
CREATE TABLE database_backup_policies (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    engine TEXT NOT NULL,
    db_name TEXT NOT NULL,
    schedule TEXT NOT NULL,
    retention_count INTEGER,
    retention_days INTEGER,
    destinations TEXT NOT NULL DEFAULT '[]',
    dump_format TEXT,
    verify_restore INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    last_status TEXT,
    last_error TEXT,
    last_dump TEXT,
    last_success_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')), scope TEXT NOT NULL DEFAULT 'database', exclusions TEXT NOT NULL DEFAULT '{}', retention_bytes INTEGER, remote_only INTEGER NOT NULL DEFAULT 0,
    UNIQUE(engine, db_name)
);
CREATE TABLE database_dumps (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    engine TEXT NOT NULL,
    file_name TEXT NOT NULL,
    db_name TEXT,
    origin TEXT NOT NULL DEFAULT 'unknown',
    size INTEGER,
    sha256 TEXT,
    verified_at TEXT,
    verify_status TEXT,
    verify_method TEXT,
    verify_detail TEXT,
    restore_tested_at TEXT,
    restore_test_status TEXT,
    restore_test_detail TEXT,
    remote_copies TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(engine, file_name)
);
CREATE INDEX idx_database_dumps_target ON database_dumps(engine, db_name);
CREATE TABLE database_query_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    owner TEXT NOT NULL,
    engine TEXT NOT NULL,
    db_name TEXT NOT NULL,
    statement TEXT NOT NULL,
    mode TEXT NOT NULL DEFAULT 'read',
    kind TEXT NOT NULL DEFAULT 'query',
    outcome TEXT NOT NULL DEFAULT 'ok',
    row_count INTEGER,
    duration_ms REAL,
    error TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_database_query_history_owner
    ON database_query_history(owner, engine, db_name, id);
CREATE TABLE database_saved_queries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    owner TEXT NOT NULL,
    name TEXT NOT NULL,
    engine TEXT NOT NULL,
    db_name TEXT NOT NULL DEFAULT '',
    statement TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(owner, engine, db_name, name)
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
CREATE INDEX idx_webhook_deliveries_app ON webhook_deliveries(app_id, id);
CREATE TABLE app_inventory (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    owner TEXT,
    criticality TEXT
        CHECK (criticality IS NULL OR criticality IN ('low', 'medium', 'high')),
    classification TEXT
        CHECK (classification IS NULL
               OR classification IN ('public', 'internal', 'restricted', 'confidential')),
    notes TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE app_hooks (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    document TEXT NOT NULL,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE teams (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT
);
CREATE TABLE team_members (
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'operator', 'viewer')),
    created_at REAL NOT NULL,
    created_by TEXT,
    PRIMARY KEY (team_id, account_id)
);
CREATE INDEX idx_team_members_account ON team_members(account_id);
CREATE TABLE projects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (team_id, slug)
);
CREATE TABLE environments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (project_id, slug)
);
CREATE TABLE account_active_team (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE
);
CREATE TABLE app_build (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    document TEXT,
    applied TEXT,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE app_container (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    method TEXT NOT NULL DEFAULT 'dockerfile'
        CHECK (method IN ('dockerfile', 'railpack', 'image')),
    image TEXT,
    dockerfile TEXT,
    context TEXT NOT NULL DEFAULT '.',
    target TEXT,
    build_args TEXT,
    build_secrets TEXT,
    container_port INTEGER,
    volumes TEXT,
    restart_policy TEXT NOT NULL DEFAULT 'unless-stopped',
    registry_server TEXT,
    registry_username TEXT,
    registry_secret TEXT,
    digest TEXT,
    updated_by TEXT,
    updated_at TEXT NOT NULL
, entrypoint TEXT, command TEXT);
CREATE TABLE app_recipes (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    recipe TEXT NOT NULL,
    kind TEXT NOT NULL,
    version TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    installed_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX idx_app_recipes_recipe ON app_recipes(recipe);
CREATE TABLE delivery_cancel_requests (
    domain TEXT PRIMARY KEY,
    holder_pid INTEGER NOT NULL,
    holder_started_at TEXT NOT NULL,
    requested_by TEXT,
    requested_at TEXT NOT NULL,
    outcome TEXT,
    decided_at TEXT
);
CREATE TABLE deploy_keys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    origin TEXT NOT NULL CHECK (origin IN ('generated', 'imported')),
    key_type TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    public_key TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT,
    rotated_at TEXT,
    last_used_at TEXT,
    pending_key_type TEXT,
    pending_fingerprint TEXT,
    pending_public_key TEXT,
    pending_since TEXT
);
CREATE TABLE deploy_key_repositories (
    repository TEXT PRIMARY KEY,
    key_id INTEGER NOT NULL REFERENCES deploy_keys(id) ON DELETE CASCADE,
    assigned_at TEXT NOT NULL
);
CREATE INDEX idx_deploy_key_repositories_key ON deploy_key_repositories(key_id);
CREATE TABLE app_source (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    submodules INTEGER NOT NULL DEFAULT 1,
    lfs TEXT NOT NULL DEFAULT 'auto' CHECK (lfs IN ('auto', 'on', 'off')),
    shallow INTEGER NOT NULL DEFAULT 1,
    watch_paths TEXT NOT NULL DEFAULT '[]',
    skip_markers INTEGER NOT NULL DEFAULT 1,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE registry_logins (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('dockerhub', 'ghcr', 'gitlab', 'ecr', 'acr', 'gar', 'custom')),
    server TEXT NOT NULL,
    username TEXT NOT NULL,
    secret_name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    last_tested_at TEXT,
    last_status TEXT,
    last_error TEXT
);
CREATE TABLE app_registry_logins (
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    login_id INTEGER NOT NULL REFERENCES registry_logins(id) ON DELETE CASCADE,
    assigned_at TEXT NOT NULL,
    assigned_by TEXT,
    PRIMARY KEY (app_id, login_id)
);
CREATE TABLE app_compose (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    compose_file TEXT,
    profiles TEXT NOT NULL DEFAULT '[]',
    build_args TEXT NOT NULL DEFAULT '[]',
    up_args TEXT NOT NULL DEFAULT '[]',
    services TEXT NOT NULL DEFAULT '[]',
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE gitlab_connections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    host TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('token', 'oauth')),
    username TEXT,
    secret_name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    last_checked_at TEXT,
    last_status TEXT,
    last_error TEXT
);
CREATE TABLE gitlab_oauth_apps (
    host TEXT PRIMARY KEY,
    client_id TEXT NOT NULL,
    secret_name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT
);
CREATE TABLE push_repos (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    branch TEXT NOT NULL,
    previous_source TEXT,
    previous_branch TEXT,
    enabled_at TEXT NOT NULL,
    enabled_by TEXT
);
CREATE TABLE app_packages (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    packages TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE database_exposures (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    engine TEXT NOT NULL,
    db_name TEXT NOT NULL,
    port INTEGER NOT NULL UNIQUE,
    bind_address TEXT NOT NULL,
    sources TEXT NOT NULL,
    tls TEXT NOT NULL CHECK (tls IN ('required', 'optional')),
    remote_user TEXT NOT NULL,
    profile TEXT NOT NULL,
    unit TEXT NOT NULL,
    firewall TEXT,
    state TEXT NOT NULL CHECK (state IN ('opening', 'exposed', 'closing')),
    created_at TEXT NOT NULL,
    created_by TEXT,
    UNIQUE (engine, db_name)
);
CREATE TABLE db_host_tls (
    engine TEXT PRIMARY KEY,
    hostname TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('acme', 'custom', 'lineage')),
    certificate TEXT,
    installed_dir TEXT NOT NULL,
    fingerprint TEXT,
    not_after TEXT,
    ssl_was TEXT,
    last_refresh_at TEXT,
    last_status TEXT,
    last_error TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE db_replication (
    engine TEXT NOT NULL DEFAULT 'postgresql',
    side TEXT NOT NULL CHECK (side IN ('primary', 'replica')),
    name TEXT NOT NULL,
    account TEXT NOT NULL,
    slot TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    source TEXT,
    listen_was TEXT,
    firewall TEXT NOT NULL DEFAULT '{}',
    passfile TEXT,
    saved_as TEXT,
    state TEXT NOT NULL DEFAULT 'prepared',
    last_error TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (engine, side, name)
);
CREATE TABLE db_instances (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    flavour TEXT NOT NULL,
    version TEXT NOT NULL,
    image TEXT NOT NULL,
    digest TEXT NOT NULL,
    previous_digest TEXT,
    host_port INTEGER NOT NULL UNIQUE,
    memory_limit_mb INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('creating', 'ready', 'upgrading', 'removing')),
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    upgraded_at TEXT
, tls_mode TEXT NOT NULL DEFAULT 'off', cpu_limit REAL, swap_limit_mb INTEGER, probe_interval_s INTEGER, probe_timeout_s INTEGER, probe_retries INTEGER, variant TEXT, image_tag TEXT, init_scripts TEXT, custom_command TEXT, custom_args TEXT);
CREATE TABLE db_instance_migrations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_key TEXT NOT NULL,
    target_name TEXT NOT NULL,
    flavour TEXT NOT NULL,
    from_version TEXT,
    to_version TEXT NOT NULL,
    state TEXT NOT NULL CHECK (
        state IN ('moving', 'done', 'rolling_back', 'rolled_back', 'failed')
    ),
    moved TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    created_by TEXT,
    finished_at TEXT
);
CREATE TABLE volume_backup_policies (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_domain TEXT NOT NULL UNIQUE,
    targets TEXT NOT NULL DEFAULT '[]',
    extra_paths TEXT NOT NULL DEFAULT '[]',
    schedule TEXT NOT NULL,
    retention_count INTEGER,
    retention_days INTEGER,
    destinations TEXT NOT NULL DEFAULT '[]',
    consistency TEXT NOT NULL DEFAULT 'live',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    last_status TEXT,
    last_error TEXT,
    last_backup TEXT,
    last_success_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
, retention_bytes INTEGER, remote_only INTEGER NOT NULL DEFAULT 0);
CREATE TABLE self_backup_schedule (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    schedule TEXT NOT NULL,
    retention_count INTEGER,
    retention_days INTEGER,
    destinations TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    last_status TEXT,
    last_error TEXT,
    last_file TEXT,
    last_success_at TEXT,
    last_verified_at TEXT,
    last_verify_status TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
, retention_bytes INTEGER, remote_only INTEGER NOT NULL DEFAULT 0);
CREATE TABLE restore_drills (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_domain TEXT NOT NULL,
    backup_id TEXT,
    trigger TEXT NOT NULL,
    ok INTEGER NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    report TEXT NOT NULL
);
CREATE INDEX idx_restore_drills_app ON restore_drills(app_domain, id DESC);
CREATE TABLE app_update_policy (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    backup_required INTEGER NOT NULL CHECK (backup_required IN (0, 1)),
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE backup_timer_options (
    unit TEXT PRIMARY KEY,
    max_runtime_seconds INTEGER,
    timezone TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE backup_failures (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at TEXT NOT NULL,
    kind TEXT NOT NULL,
    subject TEXT NOT NULL,
    destination TEXT,
    output TEXT NOT NULL,
    truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_backup_failures_subject ON backup_failures(subject, id DESC);
CREATE TABLE db_pitr (
    engine TEXT PRIMARY KEY,
    system_id TEXT NOT NULL,
    archive_path TEXT NOT NULL,
    base_every_hours INTEGER NOT NULL,
    retention_count INTEGER,
    retention_days INTEGER,
    destinations TEXT NOT NULL DEFAULT '[]',
    wal_level_was TEXT,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    last_status TEXT,
    last_error TEXT,
    last_base_at TEXT,
    last_sync_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE console_exposure (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    domain TEXT NOT NULL,
    port INTEGER NOT NULL,
    scheme TEXT NOT NULL DEFAULT 'http',
    allow_ips TEXT NOT NULL DEFAULT '[]',
    site_created INTEGER NOT NULL DEFAULT 0,
    certificate_created INTEGER NOT NULL DEFAULT 0,
    proxy_added TEXT,
    previous_public_url TEXT,
    previous_allowed_hosts TEXT,
    state TEXT NOT NULL DEFAULT 'active',
    created_at TEXT NOT NULL,
    created_by TEXT
);
CREATE TABLE site_policies (
    domain TEXT PRIMARY KEY,
    document TEXT NOT NULL,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE site_auth_users (
    domain TEXT NOT NULL,
    username TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    created_by TEXT,
    created_at TEXT NOT NULL,
    PRIMARY KEY (domain, username)
);
CREATE TABLE custom_certificates (
    name TEXT PRIMARY KEY,
    names TEXT NOT NULL DEFAULT '[]',
    subject TEXT,
    issuer TEXT,
    key_type TEXT,
    fingerprint TEXT NOT NULL,
    not_before TEXT,
    not_after TEXT,
    uploaded_by TEXT,
    uploaded_at TEXT NOT NULL
);
CREATE TABLE certificate_settings (
    domain TEXT PRIMARY KEY,
    source TEXT NOT NULL DEFAULT 'acme' CHECK (source IN ('acme', 'custom', 'lineage')),
    name TEXT,
    challenge TEXT NOT NULL DEFAULT 'http-01' CHECK (challenge IN ('http-01', 'dns-01')),
    dns_provider TEXT,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE dns_providers (
    name TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    automatic INTEGER NOT NULL DEFAULT 0,
    settings TEXT NOT NULL DEFAULT '{}',
    verified_at TEXT,
    last_error TEXT,
    created_at TEXT NOT NULL,
    created_by TEXT
);
CREATE TABLE dns_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    uuid TEXT NOT NULL UNIQUE,
    provider TEXT NOT NULL REFERENCES dns_providers(name) ON DELETE CASCADE,
    zone_id TEXT NOT NULL,
    zone_name TEXT NOT NULL,
    hostname TEXT NOT NULL,
    record_type TEXT NOT NULL,
    content TEXT NOT NULL,
    remote_id TEXT,
    owned INTEGER NOT NULL DEFAULT 1,
    proxied INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    created_by TEXT,
    unreferenced_since TEXT,
    UNIQUE (provider, hostname, record_type)
);
CREATE TABLE dns_record_refs (
    record_id INTEGER NOT NULL REFERENCES dns_records(id) ON DELETE CASCADE,
    app_domain TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (record_id, app_domain)
);
CREATE TABLE stream_exposures (
    name TEXT PRIMARY KEY,
    app_domain TEXT,
    protocol TEXT NOT NULL CHECK (protocol IN ('tcp', 'udp')),
    listen_port INTEGER NOT NULL,
    target_host TEXT NOT NULL,
    target_port INTEGER NOT NULL,
    sources TEXT NOT NULL DEFAULT '[]',
    timeout_seconds INTEGER NOT NULL DEFAULT 3600,
    firewall TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK (state IN ('opening', 'open', 'closing')),
    created_at TEXT NOT NULL,
    created_by TEXT,
    UNIQUE (protocol, listen_port)
);
CREATE TABLE tunnels (
    name TEXT PRIMARY KEY,
    provider TEXT NOT NULL REFERENCES dns_providers(name) ON DELETE CASCADE,
    account_id TEXT NOT NULL,
    tunnel_id TEXT NOT NULL,
    unit TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('creating', 'ready', 'removing')),
    created_at TEXT NOT NULL,
    created_by TEXT
);
CREATE TABLE tunnel_hostnames (
    tunnel TEXT NOT NULL REFERENCES tunnels(name) ON DELETE CASCADE,
    hostname TEXT NOT NULL UNIQUE,
    app_domain TEXT,
    service TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (tunnel, hostname)
);
CREATE TABLE site_config_versions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain TEXT NOT NULL,
    webserver TEXT NOT NULL,
    version INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    size INTEGER NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('generated', 'edit', 'restore', 'found')),
    actor TEXT,
    created_at TEXT NOT NULL,
    text TEXT NOT NULL,
    UNIQUE (domain, webserver, version)
);
CREATE INDEX idx_site_config_versions_site ON site_config_versions(domain, webserver, version);
CREATE TABLE client_certificates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_domain TEXT NOT NULL,
    name TEXT NOT NULL,
    serial TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    not_before TEXT NOT NULL,
    not_after TEXT NOT NULL,
    issued_by TEXT,
    issued_at TEXT NOT NULL,
    revoked_at TEXT,
    revoked_by TEXT,
    UNIQUE (app_domain, serial)
);
CREATE INDEX idx_client_certificates_app ON client_certificates(app_domain, id);
CREATE TABLE notification_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    notification_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    code TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL,
    channel_type TEXT NOT NULL,
    state TEXT NOT NULL
        CHECK (state IN ('retrying', 'held', 'sent', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    next_attempt_at REAL,
    last_error TEXT,
    payload TEXT
, held_for TEXT);
CREATE INDEX idx_notification_deliveries_due
    ON notification_deliveries(state, next_attempt_at);
CREATE INDEX idx_notification_deliveries_created
    ON notification_deliveries(created_at);
CREATE TABLE alert_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    metric TEXT NOT NULL,
    app_domain TEXT,
    comparator TEXT NOT NULL CHECK (comparator IN ('>', '>=', '<', '<=')),
    threshold REAL NOT NULL,
    duration_s INTEGER NOT NULL DEFAULT 300,
    hysteresis REAL NOT NULL DEFAULT 0,
    cooldown_s INTEGER NOT NULL DEFAULT 3600,
    severity TEXT NOT NULL DEFAULT 'warning' CHECK (severity IN ('warning', 'failed')),
    enabled INTEGER NOT NULL DEFAULT 1,
    remind INTEGER NOT NULL DEFAULT 0,
    note TEXT,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE TABLE alert_states (
    rule_id INTEGER NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
    subject TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL CHECK (state IN ('ok', 'firing')),
    since REAL NOT NULL,
    last_value REAL,
    announced INTEGER NOT NULL DEFAULT 0,
    announced_at REAL, acknowledged_at REAL, acknowledged_by TEXT,
    PRIMARY KEY (rule_id, subject)
);
CREATE TABLE notification_state (
    scope TEXT NOT NULL,
    item TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at REAL NOT NULL,
    PRIMARY KEY (scope, item)
);
CREATE TABLE probes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    url TEXT NOT NULL,
    method TEXT NOT NULL DEFAULT 'GET' CHECK (method IN ('GET', 'HEAD')),
    expect_status TEXT NOT NULL DEFAULT '200-399',
    expect_text TEXT,
    interval_s INTEGER NOT NULL DEFAULT 60,
    timeout_s INTEGER NOT NULL DEFAULT 10,
    fail_after INTEGER NOT NULL DEFAULT 3,
    public INTEGER NOT NULL DEFAULT 0,
    title TEXT,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE TABLE probe_state (
    probe_id INTEGER PRIMARY KEY REFERENCES probes(id) ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown', 'up', 'down')),
    since REAL NOT NULL DEFAULT 0,
    failures INTEGER NOT NULL DEFAULT 0,
    announced INTEGER NOT NULL DEFAULT 0,
    failing_since REAL,
    last_checked REAL,
    last_status INTEGER,
    last_latency_ms INTEGER,
    last_error TEXT
);
CREATE TABLE probe_results (
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    ts REAL NOT NULL,
    ok INTEGER NOT NULL,
    status INTEGER,
    latency_ms INTEGER,
    error TEXT
);
CREATE INDEX idx_probe_results_time ON probe_results(probe_id, ts);
CREATE TABLE probe_daily (
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    day INTEGER NOT NULL,
    checks INTEGER NOT NULL DEFAULT 0,
    good INTEGER NOT NULL DEFAULT 0,
    latency_sum INTEGER NOT NULL DEFAULT 0,
    latency_max INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (probe_id, day)
);
CREATE TABLE probe_incidents (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    started_at REAL NOT NULL,
    ended_at REAL,
    reason TEXT
);
CREATE INDEX idx_probe_incidents_probe ON probe_incidents(probe_id, started_at);
CREATE TABLE oidc_providers (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    issuer TEXT NOT NULL,
    client_id TEXT NOT NULL,
    scopes TEXT NOT NULL DEFAULT 'openid email profile',
    enabled INTEGER NOT NULL DEFAULT 1,
    require_email_verified INTEGER NOT NULL DEFAULT 1,
    assume_email_verified INTEGER NOT NULL DEFAULT 0,
    clock_skew_seconds INTEGER NOT NULL DEFAULT 60,
    provisioning TEXT NOT NULL DEFAULT 'off'
        CHECK (provisioning IN ('off', 'invite', 'auto')),
    default_role TEXT NOT NULL DEFAULT 'viewer'
        CHECK (default_role IN ('viewer', 'operator', 'admin')),
    default_team TEXT,
    default_team_role TEXT,
    link_by_email INTEGER NOT NULL DEFAULT 0,
    allowed_domains TEXT NOT NULL DEFAULT '[]',
    require_amr TEXT NOT NULL DEFAULT '[]',
    groups_claim TEXT NOT NULL DEFAULT 'groups',
    group_sync INTEGER NOT NULL DEFAULT 0,
    group_mappings TEXT NOT NULL DEFAULT '[]',
    redirect_uri TEXT,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
, kind TEXT NOT NULL DEFAULT 'oidc');
CREATE TABLE account_identities (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    protocol TEXT NOT NULL DEFAULT 'oidc',
    provider TEXT NOT NULL,
    issuer TEXT NOT NULL,
    subject TEXT NOT NULL,
    email TEXT,
    mapped_role TEXT,
    created_at REAL NOT NULL,
    created_by TEXT,
    last_login_at REAL,
    last_login_ip TEXT,
    UNIQUE (protocol, issuer, subject)
);
CREATE INDEX idx_account_identities_account ON account_identities(account_id);
CREATE TABLE oidc_flows (
    state_hash TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    nonce TEXT NOT NULL,
    code_verifier TEXT NOT NULL,
    binding_hash TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    next_path TEXT NOT NULL DEFAULT '/',
    client_ip TEXT NOT NULL,
    created_at REAL NOT NULL,
    expires_at REAL NOT NULL
);
CREATE INDEX idx_oidc_flows_expires ON oidc_flows(expires_at);
CREATE TABLE oidc_tickets (
    ticket_hash TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    binding_hash TEXT NOT NULL,
    client_ip TEXT NOT NULL,
    next_path TEXT NOT NULL DEFAULT '/',
    amr TEXT NOT NULL DEFAULT '[]',
    detail TEXT NOT NULL DEFAULT '',
    created_at REAL NOT NULL,
    expires_at REAL NOT NULL
);
CREATE INDEX idx_oidc_tickets_expires ON oidc_tickets(expires_at);
CREATE TABLE cloud_accounts (
    name TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    token_tail TEXT NOT NULL,
    note TEXT,
    created_at TEXT NOT NULL,
    created_by TEXT,
    verified_at TEXT,
    last_used_at TEXT
);
CREATE TABLE cloud_init_scripts (
    name TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    description TEXT,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE cloud_servers (
    node TEXT PRIMARY KEY,
    account TEXT NOT NULL,
    provider TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    address TEXT,
    location TEXT,
    plan TEXT,
    image TEXT,
    state TEXT NOT NULL,
    error TEXT,
    job_id TEXT,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE node_liveness (
    node TEXT PRIMARY KEY,
    failures INTEGER NOT NULL DEFAULT 0,
    down_since REAL,
    announced INTEGER NOT NULL DEFAULT 0,
    next_probe_at REAL,
    last_counted_at REAL,
    last_error TEXT,
    paused INTEGER NOT NULL DEFAULT 0,
    paused_reason TEXT,
    paused_by TEXT,
    paused_at TEXT
);
CREATE TABLE storage_cleanup_policy (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    document TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE storage_cleanup_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    trigger TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at TEXT NOT NULL,
    ended_at TEXT,
    mount TEXT,
    percent_before REAL,
    percent_after REAL,
    freed_bytes INTEGER,
    actions TEXT NOT NULL,
    reason TEXT,
    actor TEXT
);
CREATE TABLE node_links (
    node TEXT PRIMARY KEY,
    port INTEGER NOT NULL UNIQUE,
    state TEXT NOT NULL,
    nonce TEXT NOT NULL,
    central_host TEXT NOT NULL,
    central_port INTEGER NOT NULL,
    link_key TEXT,
    created_at TEXT NOT NULL,
    created_by TEXT,
    activated_at TEXT
);
CREATE TABLE fleet_placements (
    domain TEXT PRIMARY KEY,
    nodes TEXT NOT NULL DEFAULT '[]',
    selector TEXT NOT NULL DEFAULT '{}',
    serial TEXT,
    max_failures INTEGER,
    canary TEXT,
    rollback_on_failure INTEGER NOT NULL DEFAULT 1 CHECK (rollback_on_failure IN (0, 1)),
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE node_ssh_options (
    node TEXT PRIMARY KEY REFERENCES nodes(name) ON DELETE CASCADE,
    connect_timeout INTEGER,
    bastion_host TEXT,
    bastion_port INTEGER,
    bastion_user TEXT,
    bastion_host_key TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE app_health (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    kind TEXT NOT NULL DEFAULT 'http' CHECK (kind IN ('http', 'command')),
    method TEXT,
    scheme TEXT,
    host TEXT,
    port INTEGER,
    command TEXT,
    service TEXT,
    interval_seconds INTEGER,
    retries INTEGER,
    start_period INTEGER,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE app_applied_config (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    deployment_id INTEGER,
    document TEXT NOT NULL,
    taken_at TEXT NOT NULL
);
CREATE TABLE app_processes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    command TEXT NOT NULL,
    instances INTEGER NOT NULL DEFAULT 1 CHECK (instances BETWEEN 0 AND 32),
    memory_max_mb INTEGER,
    cpu_quota_percent INTEGER,
    tasks_max INTEGER,
    source TEXT NOT NULL DEFAULT 'operator' CHECK (source IN ('operator', 'repository')),
    updated_by TEXT,
    updated_at TEXT NOT NULL,
    UNIQUE (app_id, name)
);
CREATE TABLE app_mounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('file', 'path')),
    target TEXT NOT NULL,
    source TEXT,
    mode INTEGER NOT NULL DEFAULT 384,
    read_only INTEGER NOT NULL DEFAULT 1,
    updated_by TEXT,
    updated_at TEXT NOT NULL,
    UNIQUE (app_id, target)
);
CREATE TABLE log_drains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('loki', 'axiom', 'newrelic', 'http', 'otlp', 'syslog')),
    settings TEXT NOT NULL DEFAULT '{}',
    apps TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    cursors TEXT NOT NULL DEFAULT '{}',
    last_ok_at TEXT,
    last_error TEXT,
    last_error_at TEXT,
    shipped INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE app_hardening (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    profile TEXT NOT NULL CHECK (profile IN ('off', 'default', 'strict')),
    writable_paths TEXT NOT NULL DEFAULT '[]',
    changed_by TEXT,
    changed_at TEXT NOT NULL
);
CREATE TABLE app_unit_tuning (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    options TEXT NOT NULL DEFAULT '{}',
    changed_by TEXT,
    changed_at TEXT NOT NULL
);
CREATE TABLE app_adoption (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('proxy', 'php', 'static')),
    unit TEXT,
    webserver TEXT NOT NULL,
    site_file TEXT NOT NULL,
    root TEXT,
    upstream TEXT,
    adopted_by TEXT,
    adopted_at TEXT NOT NULL
);
CREATE TABLE app_disk (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    soft_mb INTEGER CHECK (soft_mb IS NULL OR soft_mb >= 64),
    usage TEXT,
    measured_at TEXT,
    kernel_project INTEGER,
    kernel_mount TEXT,
    changed_by TEXT,
    changed_at TEXT NOT NULL
);
CREATE TABLE app_replicas (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    ports TEXT NOT NULL DEFAULT '[]',
    running INTEGER NOT NULL DEFAULT 0,
    changed_by TEXT,
    changed_at TEXT NOT NULL
);
CREATE TABLE compose_release_images (
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    release_id TEXT NOT NULL,
    service TEXT NOT NULL,
    reference TEXT NOT NULL,
    image_id TEXT NOT NULL,
    tag TEXT NOT NULL,
    PRIMARY KEY (app_id, release_id, service)
);
CREATE TABLE custom_roles (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    permissions TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE TABLE access_bindings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    scope_kind TEXT NOT NULL CHECK (scope_kind IN ('instance', 'team', 'project', 'environment')),
    scope_id INTEGER NOT NULL DEFAULT 0,
    role TEXT NOT NULL,
    created_at REAL NOT NULL,
    created_by TEXT,
    UNIQUE (account_id, scope_kind, scope_id)
);
CREATE INDEX idx_access_bindings_account ON access_bindings(account_id);
CREATE INDEX idx_access_bindings_scope ON access_bindings(scope_kind, scope_id);
CREATE TABLE shared_variables (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope TEXT NOT NULL CHECK (scope IN ('server', 'team', 'project', 'environment', 'preview')),
    owner INTEGER NOT NULL,
    team_id INTEGER REFERENCES teams(id) ON DELETE CASCADE,
    project_id INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER REFERENCES environments(id) ON DELETE CASCADE,
    app_id INTEGER REFERENCES apps(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    secret INTEGER,
    audience TEXT NOT NULL DEFAULT 'both' CHECK (audience IN ('both', 'build', 'runtime')),
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT,
    UNIQUE (scope, owner, name),
    CHECK (
        (scope = 'server' AND team_id IS NULL AND project_id IS NULL
            AND environment_id IS NULL AND app_id IS NULL)
        OR (scope = 'team' AND team_id IS NOT NULL AND project_id IS NULL
            AND environment_id IS NULL AND app_id IS NULL)
        OR (scope = 'project' AND project_id IS NOT NULL AND team_id IS NULL
            AND environment_id IS NULL AND app_id IS NULL)
        OR (scope = 'environment' AND environment_id IS NOT NULL AND team_id IS NULL
            AND project_id IS NULL AND app_id IS NULL)
        OR (scope = 'preview' AND app_id IS NOT NULL AND team_id IS NULL
            AND project_id IS NULL AND environment_id IS NULL)
    )
);
CREATE TABLE app_env_variables (
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    audience TEXT NOT NULL DEFAULT 'both' CHECK (audience IN ('both', 'build', 'runtime')),
    expression TEXT,
    build_value TEXT,
    PRIMARY KEY (app_id, name)
);
CREATE TABLE app_tags (
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    tag TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (app_id, tag)
);
CREATE INDEX idx_app_tags_tag ON app_tags(tag);
CREATE TABLE secret_providers (
    name TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    address TEXT,
    settings TEXT NOT NULL DEFAULT '{}',
    team_id INTEGER REFERENCES teams(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE preview_options (
    app_domain TEXT PRIMARY KEY,
    inherit_env TEXT NOT NULL DEFAULT 'all' CHECK (inherit_env IN ('all', 'allowlist')),
    allow_env TEXT NOT NULL DEFAULT '[]',
    data_mode TEXT NOT NULL DEFAULT 'shared' CHECK (data_mode IN ('shared', 'empty')),
    updated_at TEXT NOT NULL
);
CREATE TABLE preview_origins (
    domain TEXT PRIMARY KEY,
    kind TEXT NOT NULL DEFAULT 'pr' CHECK (kind IN ('pr', 'branch', 'tag')),
    ref TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL,
    given_env TEXT NOT NULL DEFAULT '[]',
    owned_env TEXT NOT NULL DEFAULT '[]',
    databases TEXT NOT NULL DEFAULT '[]'
, approved_sha TEXT, approved_by TEXT);
CREATE TABLE scim_sources (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    token_hash TEXT NOT NULL,
    token_hint TEXT NOT NULL,
    token_created_at REAL NOT NULL,
    last_used_at REAL,
    last_used_ip TEXT,
    default_role TEXT NOT NULL DEFAULT 'viewer'
        CHECK (default_role IN ('viewer', 'operator', 'admin')),
    default_team TEXT,
    default_team_role TEXT,
    link_by_email INTEGER NOT NULL DEFAULT 0,
    allowed_domains TEXT NOT NULL DEFAULT '[]',
    group_sync INTEGER NOT NULL DEFAULT 0,
    group_mappings TEXT NOT NULL DEFAULT '[]',
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE UNIQUE INDEX idx_scim_sources_token ON scim_sources(token_hash);
CREATE TABLE scim_users (
    id TEXT PRIMARY KEY,
    source TEXT NOT NULL REFERENCES scim_sources(name) ON DELETE CASCADE,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    external_id TEXT,
    user_name TEXT NOT NULL,
    disabled_by_scim INTEGER NOT NULL DEFAULT 0,
    mapped_role TEXT,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    UNIQUE (source, user_name),
    UNIQUE (source, account_id)
);
CREATE INDEX idx_scim_users_external ON scim_users(source, external_id);
CREATE TABLE scim_groups (
    id TEXT PRIMARY KEY,
    source TEXT NOT NULL REFERENCES scim_sources(name) ON DELETE CASCADE,
    display_name TEXT NOT NULL,
    external_id TEXT,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    UNIQUE (source, display_name)
);
CREATE TABLE scim_group_members (
    group_id TEXT NOT NULL REFERENCES scim_groups(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES scim_users(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, user_id)
);
CREATE TABLE saml_providers (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    idp_entity_id TEXT NOT NULL,
    sso_url TEXT NOT NULL,
    certificates TEXT NOT NULL DEFAULT '[]',
    sp_entity_id TEXT NOT NULL DEFAULT '',
    subject_attribute TEXT NOT NULL DEFAULT '',
    email_attribute TEXT NOT NULL DEFAULT 'email',
    name_attribute TEXT NOT NULL DEFAULT 'displayName',
    username_attribute TEXT NOT NULL DEFAULT '',
    groups_attribute TEXT NOT NULL DEFAULT 'groups',
    clock_skew_seconds INTEGER NOT NULL DEFAULT 60,
    provisioning TEXT NOT NULL DEFAULT 'off'
        CHECK (provisioning IN ('off', 'invite', 'auto')),
    default_role TEXT NOT NULL DEFAULT 'viewer'
        CHECK (default_role IN ('viewer', 'operator', 'admin')),
    default_team TEXT,
    default_team_role TEXT,
    link_by_email INTEGER NOT NULL DEFAULT 0,
    allowed_domains TEXT NOT NULL DEFAULT '[]',
    require_email_verified INTEGER NOT NULL DEFAULT 0,
    assume_email_verified INTEGER NOT NULL DEFAULT 1,
    require_amr TEXT NOT NULL DEFAULT '[]',
    group_sync INTEGER NOT NULL DEFAULT 0,
    group_mappings TEXT NOT NULL DEFAULT '[]',
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE TABLE saml_assertions (
    assertion_hash TEXT PRIMARY KEY,
    expires_at REAL NOT NULL
);
CREATE INDEX idx_saml_assertions_expires ON saml_assertions(expires_at);
CREATE TABLE ldap_directories (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    host TEXT NOT NULL,
    port INTEGER NOT NULL DEFAULT 636,
    tls TEXT NOT NULL DEFAULT 'ldaps' CHECK (tls IN ('ldaps', 'starttls', 'none')),
    ca_file TEXT,
    bind_dn TEXT NOT NULL DEFAULT '',
    user_base TEXT NOT NULL,
    user_filter TEXT NOT NULL,
    subject_attribute TEXT NOT NULL DEFAULT 'entryUUID',
    email_attribute TEXT NOT NULL DEFAULT 'mail',
    name_attribute TEXT NOT NULL DEFAULT 'displayName',
    username_attribute TEXT NOT NULL DEFAULT 'uid',
    groups_attribute TEXT NOT NULL DEFAULT 'memberOf',
    group_base TEXT NOT NULL DEFAULT '',
    group_filter TEXT NOT NULL DEFAULT '',
    timeout_seconds INTEGER NOT NULL DEFAULT 10,
    provisioning TEXT NOT NULL DEFAULT 'off'
        CHECK (provisioning IN ('off', 'invite', 'auto')),
    default_role TEXT NOT NULL DEFAULT 'viewer'
        CHECK (default_role IN ('viewer', 'operator', 'admin')),
    default_team TEXT,
    default_team_role TEXT,
    link_by_email INTEGER NOT NULL DEFAULT 0,
    allowed_domains TEXT NOT NULL DEFAULT '[]',
    require_email_verified INTEGER NOT NULL DEFAULT 0,
    assume_email_verified INTEGER NOT NULL DEFAULT 1,
    group_sync INTEGER NOT NULL DEFAULT 0,
    group_mappings TEXT NOT NULL DEFAULT '[]',
    created_at REAL NOT NULL,
    created_by TEXT,
    updated_at REAL NOT NULL,
    updated_by TEXT
);
CREATE TABLE app_rollout (
    app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    history_keep INTEGER,
    stop_timeout INTEGER,
    stop_signal TEXT,
    pause_on_rollback INTEGER NOT NULL DEFAULT 1,
    paused_at TEXT,
    paused_by TEXT,
    paused_reason TEXT,
    updated_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE deploy_freezes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER REFERENCES apps(id) ON DELETE CASCADE,
    reason TEXT NOT NULL,
    starts_at TEXT NOT NULL,
    ends_at TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL,
    lifted_at TEXT,
    lifted_by TEXT
);
CREATE INDEX idx_deploy_freezes_app ON deploy_freezes(app_id);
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
CREATE TABLE preview_policy (
    app_domain TEXT PRIMARY KEY,
    domain_template TEXT,
    noindex INTEGER NOT NULL DEFAULT 1,
    fork_policy TEXT NOT NULL DEFAULT 'refuse' CHECK (fork_policy IN ('refuse', 'approve')),
    data_seed TEXT NOT NULL DEFAULT 'none' CHECK (data_seed IN ('none', 'clone')),
    updated_at TEXT NOT NULL
);
CREATE TABLE fleet_builders (
    domain TEXT PRIMARY KEY,
    node TEXT NOT NULL REFERENCES nodes(name) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE node_teams (
    node TEXT PRIMARY KEY REFERENCES nodes(name) ON DELETE CASCADE,
    team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE RESTRICT,
    assigned_at TEXT NOT NULL,
    assigned_by TEXT
);
CREATE INDEX idx_node_teams_team ON node_teams(team_id);
CREATE TABLE account_password_resets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL UNIQUE,
    expires_at REAL NOT NULL,
    used_at REAL,
    created_at REAL NOT NULL,
    requested_ip TEXT
);
CREATE INDEX idx_account_password_resets_account
    ON account_password_resets(account_id);
CREATE TABLE resource_tags (
    kind TEXT NOT NULL CHECK (kind IN ('database', 'service')),
    name TEXT NOT NULL,
    tag TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (kind, name, tag)
);
CREATE INDEX idx_resource_tags_tag ON resource_tags(tag);
CREATE TRIGGER trg_apps_environment_insert
BEFORE INSERT ON apps
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_apps_environment_update
BEFORE UPDATE OF project_id, environment_id ON apps
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_sites_environment_insert
BEFORE INSERT ON sites
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_sites_environment_update
BEFORE UPDATE OF project_id, environment_id ON sites
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_databases_environment_insert
BEFORE INSERT ON databases
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_databases_environment_update
BEFORE UPDATE OF project_id, environment_id ON databases
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_backup_schedules_environment_insert
BEFORE INSERT ON backup_schedules
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TRIGGER trg_backup_schedules_environment_update
BEFORE UPDATE OF project_id, environment_id ON backup_schedules
WHEN NEW.environment_id IS NOT NULL
    AND NEW.project_id IS NOT (SELECT project_id FROM environments WHERE id = NEW.environment_id)
BEGIN
    SELECT RAISE(ABORT, 'the environment does not belong to the project');
END;
CREATE TABLE roles (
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
CREATE TABLE account_roles (
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    created_at REAL NOT NULL,
    created_by TEXT,
    PRIMARY KEY (account_id, role)
);
CREATE INDEX idx_account_roles_role ON account_roles(role);
CREATE TABLE fleet_desired (
    version INTEGER PRIMARY KEY AUTOINCREMENT,
    resource TEXT NOT NULL,
    name TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT 'fleet',
    value TEXT NOT NULL,
    secret_paths TEXT NOT NULL DEFAULT '[]',
    change_id TEXT NOT NULL,
    changed_by TEXT NOT NULL,
    changed_at TEXT NOT NULL,
    UNIQUE (resource, name, scope)
);
CREATE TABLE fleet_managed (
    resource TEXT NOT NULL,
    name TEXT NOT NULL,
    central TEXT NOT NULL,
    version INTEGER NOT NULL,
    fingerprint TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'managed',
    change_id TEXT NOT NULL,
    applied_by TEXT NOT NULL,
    applied_at TEXT NOT NULL,
    overridden_at TEXT,
    restore_requested_at TEXT,
    PRIMARY KEY (resource, name)
);
CREATE TABLE fleet_node_settings (
    node TEXT PRIMARY KEY,
    mode TEXT NOT NULL DEFAULT 'managed',
    changed_by TEXT,
    changed_at TEXT,
    resync_requested_at TEXT
);
CREATE TABLE fleet_central_calls (
    central TEXT PRIMARY KEY,
    first_call_at REAL NOT NULL,
    last_call_at REAL NOT NULL,
    heartbeat_s INTEGER
);
CREATE TABLE source_leases (
    central TEXT NOT NULL,
    lease_key TEXT NOT NULL,
    host TEXT NOT NULL,
    installation_id INTEGER NOT NULL,
    repos TEXT NOT NULL DEFAULT '[]',
    permissions TEXT NOT NULL DEFAULT '{}',
    token_name TEXT NOT NULL,
    received_at REAL NOT NULL,
    expires_at REAL NOT NULL,
    PRIMARY KEY (central, lease_key)
);
CREATE TABLE source_lease_grants (
    node TEXT NOT NULL,
    lease_key TEXT NOT NULL,
    host TEXT NOT NULL,
    installation_id INTEGER NOT NULL,
    repos TEXT NOT NULL DEFAULT '[]',
    state TEXT NOT NULL,
    pushed_at REAL,
    expires_at REAL,
    error TEXT,
    updated_at REAL NOT NULL,
    PRIMARY KEY (node, lease_key)
);
CREATE TABLE source_forwards (
    id TEXT PRIMARY KEY,
    delivery TEXT NOT NULL,
    node TEXT NOT NULL,
    kind TEXT NOT NULL,
    repo TEXT NOT NULL,
    ref TEXT,
    number INTEGER,
    commit_sha TEXT,
    event TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at REAL,
    error TEXT,
    answer TEXT,
    created_at REAL NOT NULL,
    delivered_at REAL
);
CREATE INDEX idx_source_forwards_state ON source_forwards(state, next_attempt_at);
CREATE INDEX idx_source_forwards_created ON source_forwards(created_at);
CREATE TABLE source_follows (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    forward_id TEXT NOT NULL,
    node TEXT NOT NULL,
    domain TEXT NOT NULL,
    kind TEXT NOT NULL,
    repo TEXT NOT NULL,
    installation_id INTEGER,
    ref TEXT,
    environment TEXT NOT NULL,
    environment_url TEXT,
    job_id TEXT,
    number INTEGER,
    action TEXT,
    provider_ref INTEGER,
    comment_ref TEXT,
    last_state TEXT,
    state TEXT NOT NULL DEFAULT 'active',
    detail TEXT,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    finished_at REAL
);
CREATE INDEX idx_source_follows_state ON source_follows(state, updated_at);
CREATE TABLE db_server_defaults (
    flavour TEXT PRIMARY KEY,
    server_key TEXT NOT NULL,
    set_by TEXT,
    set_at TEXT NOT NULL
);
CREATE TABLE authdns_server (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    engine TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('primary', 'secondary')),
    hostname TEXT,
    listen TEXT NOT NULL DEFAULT '[]',
    primary_address TEXT,
    firewall TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL
);
CREATE TABLE authdns_zones (
    name TEXT PRIMARY KEY,
    nameservers TEXT NOT NULL DEFAULT '[]',
    contact TEXT NOT NULL,
    default_ttl INTEGER NOT NULL DEFAULT 3600,
    dnssec INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT
);
CREATE TABLE authdns_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    zone TEXT NOT NULL REFERENCES authdns_zones(name) ON DELETE CASCADE,
    name TEXT NOT NULL,
    type TEXT NOT NULL,
    ttl INTEGER,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT,
    UNIQUE (zone, name, type, content)
);
CREATE INDEX idx_authdns_records_zone ON authdns_records(zone, name);
CREATE TABLE authdns_secondaries (
    address TEXT PRIMARY KEY,
    hostname TEXT,
    added_at TEXT NOT NULL,
    added_by TEXT
);
INSERT INTO schema_version(version) VALUES(16);
