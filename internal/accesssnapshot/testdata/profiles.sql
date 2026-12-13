-- Synthetic only. No credential, email, token or user data is inserted.
PRAGMA foreign_keys = ON;
INSERT INTO schema_version (version, applied_at) VALUES (18, '2026-01-01');
INSERT INTO teams (id, slug, name, created_at) VALUES
  (1, 'one', 'One', 1), (2, 'two', 'Two', 1);
INSERT INTO projects (id, team_id, slug, name, created_at) VALUES
  (11, 1, 'first', 'First', 1), (12, 1, 'next', 'Next', 1), (21, 2, 'other', 'Other', 1);
INSERT INTO environments (id, project_id, slug, name, created_at) VALUES
  (111, 11, 'a', 'A', 1), (112, 11, 'b', 'B', 1), (211, 21, 'c', 'C', 1);
INSERT INTO apps (id, domain, app_path, is_static, project_id, environment_id) VALUES
  (1001, 'static.example.test', '/synthetic/one', 1, 11, 111),
  (1002, 'worker.example.test', '/synthetic/two', 0, 11, 111),
  (1003, 'other.example.test', '/synthetic/three', 0, 21, 211),
  (1004, 'next.example.test', '/synthetic/four', 0, 11, 112),
  (1005, 'project.example.test', '/synthetic/five', 1, 12, NULL);
INSERT INTO services (id, app_id, name, unit_file, working_directory, command) VALUES
  (2002, 1002, 'worker.service', '', '', ''),
  (2003, 1003, 'other.service', '', '', ''),
  (2004, 1004, 'next.service', '', '', '');
INSERT INTO accounts (id, username, role, status, created_at, updated_at) VALUES
  (101, 'fixture-a', 'viewer', 'active', 1, 1),
  (102, 'fixture-b', 'viewer', 'active', 1, 1),
  (103, 'fixture-c', 'viewer', 'disabled', 1, 1),
  (104, 'fixture-d', 'viewer', 'active', 1, 1),
  (105, 'fixture-e', 'viewer', 'active', 1, 1);
INSERT INTO roles (name, kind, label, permissions, created_at, updated_at) VALUES
  ('fixture-reader', 'custom', 'Reader', '["apps.read", "self"]', 1, 1),
  ('fixture-runner', 'custom', 'Runner', '["apps.operate", "self"]', 1, 1);
INSERT INTO account_roles (account_id, role, position, created_at) VALUES
  (101, 'viewer', 0, 1), (102, 'viewer', 0, 1), (103, 'viewer', 0, 1),
  (104, 'fixture-reader', 0, 1), (104, 'fixture-runner', 1, 1),
  (105, 'viewer', 0, 1);
INSERT INTO team_members (team_id, account_id, role, created_at) VALUES
  (1, 101, 'viewer', 1), (2, 105, 'operator', 1);
INSERT INTO access_bindings (account_id, scope_kind, scope_id, role, created_at) VALUES
  (102, 'environment', 111, 'operator', 1),
  (104, 'project', 11, 'fixture-reader', 1),
  (105, 'project', 12, 'operator', 1);
