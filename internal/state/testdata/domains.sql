-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic v18 schema, with the v14 columns folded into the v8 table.
CREATE TABLE domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    domain TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('primary','alias','redirect')),
    created_at TEXT,
    port INTEGER,
    enabled INTEGER NOT NULL DEFAULT 1,
    certificate TEXT NOT NULL DEFAULT 'shared'
);
CREATE INDEX idx_domains_app_id ON domains(app_id);
CREATE UNIQUE INDEX idx_domains_one_primary ON domains(app_id) WHERE kind='primary';

-- App 1 has no rows. App 3 has a redirect but no primary. App 2 has its
-- primary recorded last and its aliases out of alphabetical order.
INSERT INTO apps (id,domain,app_type,app_path,is_static,created_at,webhook_secret)
VALUES (3,'legacy.example.test','static','/srv/legacy',1,'2026-01-03T00:00:00','PRIVATE');
INSERT INTO domains (id,app_id,domain,kind,created_at,port,enabled,certificate) VALUES
    (1,2,'old.example.test','redirect','PRIVATE-created',NULL,0,'PRIVATE-certificate'),
    (2,2,'z.example.test','alias','PRIVATE-created',60001,1,'PRIVATE-certificate'),
    (3,3,'legacy-old.example.test','redirect','PRIVATE-created',NULL,1,'PRIVATE-certificate'),
    (4,2,'www.example.test','redirect','PRIVATE-created',NULL,1,'PRIVATE-certificate'),
    (5,2,'*.app.example.test','alias','PRIVATE-created',60002,0,'PRIVATE-certificate'),
    (6,2,'app.example.test','primary','PRIVATE-created',NULL,1,'PRIVATE-certificate');
