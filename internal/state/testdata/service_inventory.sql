-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Add to snapshot.sql in an isolated test database. Replace its abbreviated
-- services table with the exact columns and defaults from core/store.py.
DROP TABLE services;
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
CREATE INDEX IF NOT EXISTS idx_services_app_id ON services(app_id);
CREATE INDEX IF NOT EXISTS idx_services_name ON services(name);

-- An empty but valid application, then a second team with the same
-- project/environment slugs. Neither slugs nor service names select owners.
UPDATE apps SET project_id=1,environment_id=1 WHERE id=1;
INSERT INTO teams (id,slug,name,created_at) VALUES (2,'other','Other',123);
INSERT INTO projects (id,team_id,slug,name,created_at) VALUES (2,2,'shop','Shop',123);
INSERT INTO environments (id,project_id,slug,name,created_at) VALUES (2,2,'production','Production',123);
INSERT INTO apps (id,domain,app_type,app_path,project_id,environment_id,created_at)
VALUES (3,'other.example.test','python','PRIVATE-app',2,2,'2026-01-01T00:00:00');

INSERT INTO services (id,app_id,name,enabled,status,created_at,unit_file,working_directory,command) VALUES
    (1,2,'api@green',0,'active','2026-01-01 00:00:00','PRIVATE-unit','PRIVATE-working','PRIVATE-command'),
    (2,2,'worker-v2.service',0,'failed','2026-01-02T00:00:00','PRIVATE-unit','PRIVATE-working','PRIVATE-command'),
    (3,3,'other-app',1,'active','2026-01-04T00:00:00','PRIVATE-unit','PRIVATE-working','PRIVATE-command'),
    (4,2,'Batch_1',1,'inactive','2026-01-02T00:00:00','PRIVATE-unit','PRIVATE-working','PRIVATE-command'),
    (5,2,'api@blue',1,'active','2026-01-03T00:00:00.123456','PRIVATE-unit','PRIVATE-working','PRIVATE-command');
UPDATE services SET user='PRIVATE-user',"group"='PRIVATE-group',port=65431,
    environment='{"PRIVATE-variable":"PRIVATE-secret"}',updated_at='PRIVATE-updated';
