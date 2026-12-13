// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// DDL from src/noust/core/schema_v17.py and schema_v18.py at
// 7dc982b8e1c8e5a472e2a0d538187e491637cc4e, in upstream fragment order.
// Empty fragments contribute no statements. No Python at runtime.
package upgrade

type object struct{ kind, name, ddl string }
type column struct{ table, name, definition string }
type release struct {
	version int
	first   string
	objects []object
	columns []column
}

var ladder = [...]release{

	{version: 17, first: "4.2.0", objects: []object{
		{"table", "account_dashboards", `CREATE TABLE IF NOT EXISTS account_dashboards (
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    name TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('server', 'fleet')),
    position INTEGER NOT NULL DEFAULT 0,
    layout TEXT NOT NULL,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    PRIMARY KEY (account_id, id)
);`},
		{"table", "installed_software", `CREATE TABLE IF NOT EXISTS installed_software (
    component TEXT PRIMARY KEY,
    packages TEXT NOT NULL DEFAULT '[]',
    repository_files TEXT NOT NULL DEFAULT '[]',
    installed_at TEXT NOT NULL,
    actor TEXT,
    via TEXT NOT NULL
);`},
	}, columns: []column{}},
	{version: 18, first: "4.3.0", objects: []object{
		{"table", "first_deploys", `CREATE TABLE IF NOT EXISTS first_deploys (
    job_id TEXT PRIMARY KEY,
    domain TEXT NOT NULL,
    origin TEXT NOT NULL,
    source TEXT,
    branch TEXT,
    app_type TEXT,
    recipe TEXT,
    project_id INTEGER,
    environment_id INTEGER,
    created_at TEXT NOT NULL,
    dismissed_at TEXT
);`},
		{"index", "idx_first_deploys_domain", `CREATE INDEX IF NOT EXISTS idx_first_deploys_domain ON first_deploys(domain);`},
		{"table", "domain_registrations", `CREATE TABLE IF NOT EXISTS domain_registrations (
    domain TEXT PRIMARY KEY,
    status TEXT NOT NULL,
    expires_at TEXT,
    rdap_base TEXT,
    checked_at TEXT NOT NULL,
    next_check_at TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT ''
);`},
		{"table", "domain_registrables", `CREATE TABLE IF NOT EXISTS domain_registrables (
    name TEXT PRIMARY KEY,
    registrable TEXT NOT NULL,
    found_at TEXT NOT NULL
);`},
		{"index", "idx_domain_registrables_domain", `CREATE INDEX IF NOT EXISTS idx_domain_registrables_domain ON domain_registrables(registrable);`},
		{"table", "cron_once_history", `CREATE TABLE IF NOT EXISTS cron_once_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    command TEXT NOT NULL,
    app_domain TEXT NOT NULL DEFAULT '',
    run_as TEXT NOT NULL DEFAULT '',
    working_directory TEXT NOT NULL DEFAULT '',
    timeout INTEGER,
    service TEXT NOT NULL DEFAULT '',
    run_at TEXT NOT NULL,
    started_at TEXT,
    finished_at TEXT,
    result TEXT NOT NULL,
    exit_code INTEGER,
    late INTEGER NOT NULL DEFAULT 0,
    output TEXT NOT NULL DEFAULT '',
    retired_at TEXT NOT NULL
);`},
		{"index", "idx_cron_once_history_task", `CREATE UNIQUE INDEX IF NOT EXISTS idx_cron_once_history_task ON cron_once_history(name, run_at);`},
		{"index", "idx_cron_once_history_retired", `CREATE INDEX IF NOT EXISTS idx_cron_once_history_retired ON cron_once_history(retired_at);`},
		{"table", "backup_central_held", `CREATE TABLE IF NOT EXISTS backup_central_held (
    central TEXT NOT NULL,
    kind TEXT NOT NULL,
    item_id TEXT NOT NULL,
    sha256 TEXT,
    held_at TEXT NOT NULL,
    PRIMARY KEY (central, kind, item_id)
);`},
		{"table", "backup_central_syncs", `CREATE TABLE IF NOT EXISTS backup_central_syncs (
    central TEXT PRIMARY KEY,
    synced_at TEXT NOT NULL,
    held INTEGER NOT NULL
);`},
		{"table", "collected_backups", `CREATE TABLE IF NOT EXISTS collected_backups (
    node TEXT NOT NULL,
    kind TEXT NOT NULL,
    item_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    folder TEXT NOT NULL,
    origin TEXT NOT NULL,
    created_at TEXT NOT NULL,
    collected_at TEXT NOT NULL,
    size INTEGER NOT NULL,
    files TEXT NOT NULL,
    verified TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'held',
    meta TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY (node, kind, item_id)
);`},
		{"index", "idx_collected_backups_owner", `CREATE INDEX IF NOT EXISTS idx_collected_backups_owner ON collected_backups(node, kind, owner);`},
		{"table", "collect_nodes", `CREATE TABLE IF NOT EXISTS collect_nodes (
    node TEXT PRIMARY KEY,
    follow INTEGER,
    last_pass_at TEXT,
    last_ok_at TEXT,
    last_error TEXT,
    last_error_code TEXT,
    failures INTEGER NOT NULL DEFAULT 0,
    fingerprint TEXT,
    support TEXT
);`},
		{"table", "collect_settings", `CREATE TABLE IF NOT EXISTS collect_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`},
		{"table", "pending_sends", `CREATE TABLE IF NOT EXISTS pending_sends (
    kind TEXT NOT NULL,
    item_id TEXT NOT NULL,
    destination TEXT NOT NULL,
    owner TEXT NOT NULL,
    copy_created_at TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    permanent INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    failed_at TEXT NOT NULL,
    last_attempt_at TEXT NOT NULL,
    next_attempt_at TEXT NOT NULL,
    noticed_at TEXT,
    failure_id INTEGER,
    PRIMARY KEY (kind, item_id, destination)
);`},
		{"index", "idx_pending_sends_due", `CREATE INDEX IF NOT EXISTS idx_pending_sends_due ON pending_sends(next_attempt_at);`},
		{"index", "idx_pending_sends_destination", `CREATE INDEX IF NOT EXISTS idx_pending_sends_destination ON pending_sends(destination);`},
		{"table", "caller_policy", `CREATE TABLE IF NOT EXISTS caller_policy (
    caller TEXT NOT NULL CHECK (caller IN ('token', 'assistant')),
    environment TEXT NOT NULL CHECK (environment IN ('production', 'other')),
    permission TEXT NOT NULL,
    value TEXT NOT NULL CHECK (value IN ('alone', 'propose', 'never')),
    updated_at TEXT NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (caller, environment, permission)
);`},
		{"table", "credential_clients", `CREATE TABLE IF NOT EXISTS credential_clients (
    credential TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('client_info', 'user_agent')),
    name TEXT NOT NULL,
    version TEXT NOT NULL DEFAULT '',
    first_seen TEXT NOT NULL,
    last_seen TEXT NOT NULL,
    PRIMARY KEY (credential, source, name, version)
);`},
		{"index", "idx_credential_clients_seen", `CREATE INDEX IF NOT EXISTS idx_credential_clients_seen ON credential_clients(credential, last_seen);`},
		{"table", "assistant_settings", `CREATE TABLE IF NOT EXISTS assistant_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0,
    preset TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    api_key TEXT NOT NULL DEFAULT '',
    key_set_at TEXT,
    location TEXT NOT NULL DEFAULT 'unknown',
    flow_reason TEXT NOT NULL DEFAULT '',
    mask_personal INTEGER NOT NULL DEFAULT 1,
    limits TEXT NOT NULL DEFAULT '{}',
    prices TEXT NOT NULL DEFAULT '{}',
    currency TEXT NOT NULL DEFAULT 'USD',
    probe TEXT NOT NULL DEFAULT '{}',
    probed_at TEXT,
    updated_at TEXT NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    private_host TEXT NOT NULL DEFAULT ''
);`},
		{"table", "assistant_conversations", `CREATE TABLE IF NOT EXISTS assistant_conversations (
    id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    markers TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`},
		{"index", "idx_assistant_conversations_account", `CREATE INDEX IF NOT EXISTS idx_assistant_conversations_account
    ON assistant_conversations(account_id, updated_at);`},
		{"table", "assistant_messages", `CREATE TABLE IF NOT EXISTS assistant_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    role TEXT NOT NULL,
    content TEXT NOT NULL DEFAULT '',
    tool_calls TEXT,
    tool_call_id TEXT,
    created_at TEXT NOT NULL
);`},
		{"index", "idx_assistant_messages_seq", `CREATE UNIQUE INDEX IF NOT EXISTS idx_assistant_messages_seq
    ON assistant_messages(conversation_id, seq);`},
		{"table", "assistant_usage", `CREATE TABLE IF NOT EXISTS assistant_usage (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    at TEXT NOT NULL,
    model TEXT NOT NULL,
    prompt_tokens INTEGER NOT NULL,
    completion_tokens INTEGER NOT NULL,
    estimated INTEGER NOT NULL DEFAULT 0,
    cost REAL
);`},
		{"index", "idx_assistant_usage_conversation", `CREATE INDEX IF NOT EXISTS idx_assistant_usage_conversation ON assistant_usage(conversation_id);`},
		{"index", "idx_assistant_usage_at", `CREATE INDEX IF NOT EXISTS idx_assistant_usage_at ON assistant_usage(at);`},
		{"table", "assistant_actions", `CREATE TABLE IF NOT EXISTS assistant_actions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    conversation_id TEXT NOT NULL,
    tool TEXT NOT NULL,
    at TEXT NOT NULL
);`},
		{"index", "idx_assistant_actions_account", `CREATE INDEX IF NOT EXISTS idx_assistant_actions_account ON assistant_actions(account_id, at);`},
		{"table", "assistant_turns", `CREATE TABLE IF NOT EXISTS assistant_turns (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'running',
    question TEXT NOT NULL DEFAULT '',
    page TEXT NOT NULL DEFAULT '{}',
    server TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT 'unknown',
    answer TEXT NOT NULL DEFAULT '',
    citations TEXT NOT NULL DEFAULT '{}',
    steps TEXT NOT NULL DEFAULT '[]',
    not_offered TEXT NOT NULL DEFAULT '[]',
    warnings TEXT NOT NULL DEFAULT '[]',
    stop TEXT,
    error TEXT,
    usage TEXT NOT NULL DEFAULT '{}',
    started_at TEXT NOT NULL,
    ended_at TEXT
);`},
		{"index", "idx_assistant_turns_seq", `CREATE UNIQUE INDEX IF NOT EXISTS idx_assistant_turns_seq
    ON assistant_turns(conversation_id, seq);`},
		{"table", "assistant_proposals", `CREATE TABLE IF NOT EXISTS assistant_proposals (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    turn_id TEXT NOT NULL,
    account_id INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    tool TEXT NOT NULL,
    klass TEXT NOT NULL,
    state TEXT NOT NULL,
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    query TEXT NOT NULL DEFAULT '[]',
    body TEXT,
    fingerprint TEXT NOT NULL,
    request_id TEXT NOT NULL,
    template TEXT NOT NULL DEFAULT '',
    permission TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT 'production',
    server TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '{}',
    effect TEXT NOT NULL DEFAULT '',
    why TEXT NOT NULL DEFAULT '{}',
    facts TEXT NOT NULL DEFAULT '[]',
    plan TEXT,
    needs TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    decided_at TEXT,
    decided_by TEXT,
    result TEXT,
    output TEXT,
    status INTEGER,
    approval INTEGER,
    job_id TEXT,
    verified INTEGER NOT NULL DEFAULT 0,
    told INTEGER NOT NULL DEFAULT 0
);`},
		{"index", "idx_assistant_proposals_conversation", `CREATE INDEX IF NOT EXISTS idx_assistant_proposals_conversation
    ON assistant_proposals(conversation_id, seq);`},
		{"table", "docker_image_checks", `CREATE TABLE IF NOT EXISTS docker_image_checks (
    reference TEXT PRIMARY KEY,
    state TEXT NOT NULL,
    local_digest TEXT,
    remote_digest TEXT,
    current_version TEXT,
    latest_version TEXT,
    latest_created TEXT,
    change TEXT NOT NULL DEFAULT '',
    floating INTEGER NOT NULL DEFAULT 0,
    method TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT '',
    checked_at TEXT NOT NULL
);`},
		{"table", "docker_stack_versions", `CREATE TABLE IF NOT EXISTS docker_stack_versions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain TEXT NOT NULL,
    version INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    size INTEGER NOT NULL,
    source TEXT NOT NULL,
    actor TEXT,
    reason TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    text TEXT NOT NULL
);`},
		{"index", "idx_docker_stack_versions_stack", `CREATE UNIQUE INDEX IF NOT EXISTS idx_docker_stack_versions_stack
    ON docker_stack_versions(domain, version);`},
		{"table", "job_errors", `CREATE TABLE IF NOT EXISTS job_errors (
    job_id TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    code TEXT NOT NULL,
    params TEXT NOT NULL DEFAULT '{}',
    output TEXT
);`},
		{"table", "compose_accepted", `CREATE TABLE IF NOT EXISTS compose_accepted (
    domain TEXT PRIMARY KEY,
    findings TEXT NOT NULL DEFAULT '[]',
    source TEXT NOT NULL,
    accepted_by TEXT NOT NULL DEFAULT '',
    accepted_at TEXT NOT NULL,
    inherited INTEGER NOT NULL DEFAULT 0
);`},
		{"table", "compose_gate_state", `CREATE TABLE IF NOT EXISTS compose_gate_state (
    domain TEXT PRIMARY KEY,
    state TEXT NOT NULL CHECK (state IN ('pending', 'refused')),
    detail TEXT NOT NULL DEFAULT '',
    noted_at TEXT NOT NULL
);`},
	}, columns: []column{
		{"collected_backups", "meta", "TEXT NOT NULL DEFAULT '{}'"},
		{"approval_requests", "caller", "TEXT"},
		{"approval_requests", "origin", "TEXT"},
		{"approval_requests", "environment", "TEXT"},
		{"approval_requests", "domain", "TEXT"},
		{"approval_requests", "needs", "TEXT"},
		{"approval_requests", "client", "TEXT"},
		{"assistant_settings", "private_host", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_proposals", "template", "TEXT NOT NULL DEFAULT ''"},
	}},
}
