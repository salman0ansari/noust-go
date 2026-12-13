-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- From Noust 7dc982b8e1c8e5a472e2a0d538187e491637cc4e, fresh schema projection only.
-- Unassigned system role definitions only. The stamp is a bound UNIX time.
INSERT INTO roles (name, kind, label, description, permissions, created_at, created_by, updated_at, updated_by) VALUES
  ('viewer', 'seeded', 'Viewer',
   'Sees everything, with secrets redacted, and changes nothing.',
   '["apps.read", "backups.read", "databases.read", "docker.read", "fleet.read", "self", "server.read", "settings.read", "teams.read"]', ?1, 'noust', ?1, 'noust'),
  ('operator', 'seeded', 'Operator',
   'Runs what exists: restarts, renewals, backups and deployments.',
   '["apps.deploy", "apps.operate", "apps.read", "assistant.use", "backups.read", "backups.run", "databases.read", "docker.read", "fleet.read", "self", "server.read", "settings.read", "teams.read"]', ?1, 'noust', ?1, 'noust'),
  ('admin', 'seeded', 'Administrator',
   'Creates, configures and deletes, and governs accounts, security and the audit log.',
   '["accounts.manage", "accounts.read", "apps.deploy", "apps.manage", "apps.operate", "apps.read", "apps.terminal", "assistant.use", "audit.manage", "audit.read", "backups.collect", "backups.manage", "backups.read", "backups.run", "compliance.read", "databases.manage", "databases.read", "databases.write", "docker.manage", "docker.read", "fleet.manage", "fleet.read", "root_equivalent", "secrets.reveal", "security.manage", "self", "server.host_access", "server.manage", "server.read", "server.terminal", "settings.manage", "settings.read", "teams.manage", "teams.read"]', ?1, 'noust', ?1, 'noust'),
  ('security', 'seeded', 'Security officer',
   'Governs security settings, accounts and the audit log; deploys and changes nothing else.',
   '["accounts.manage", "accounts.read", "apps.read", "audit.manage", "audit.read", "backups.read", "compliance.read", "databases.read", "docker.read", "fleet.read", "security.manage", "self", "server.read", "settings.read", "teams.read"]', ?1, 'noust', ?1, 'noust'),
  ('auditor', 'seeded', 'Auditor',
   'Sees everything, the accounts and the whole audit log.',
   '["accounts.read", "apps.read", "audit.read", "backups.read", "compliance.read", "databases.read", "docker.read", "fleet.read", "self", "server.read", "settings.read", "teams.read"]', ?1, 'noust', ?1, 'noust'),
  ('owner', 'protected', 'Owner',
   'Holds every permission there is. It cannot be edited or deleted.',
   '["accounts.manage", "accounts.read", "apps.deploy", "apps.manage", "apps.operate", "apps.read", "apps.terminal", "assistant.use", "audit.manage", "audit.read", "backups.collect", "backups.manage", "backups.read", "backups.run", "compliance.read", "databases.manage", "databases.read", "databases.write", "docker.manage", "docker.read", "fleet.manage", "fleet.read", "root_equivalent", "secrets.reveal", "security.manage", "self", "server.host_access", "server.manage", "server.read", "server.terminal", "settings.manage", "settings.read", "teams.manage", "teams.read"]', ?1, 'noust', ?1, 'noust');
