-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic v18 one-time task records. All private values are test markers.
CREATE TABLE cron_once_history (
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
);
CREATE UNIQUE INDEX idx_cron_once_history_task ON cron_once_history(name, run_at);
CREATE INDEX idx_cron_once_history_retired ON cron_once_history(retired_at);

-- The first record is old; a snapshot reader must neither prune nor hide it.
-- Two records share a scheduled time. The higher ID must be first.
INSERT INTO cron_once_history VALUES
    (1,'PRIVATE-old','PRIVATE-command','PRIVATE.example.test','PRIVATE-user','/PRIVATE-dir',120,'PRIVATE-service',
     '2024-02-29T10:30:00-06:00','2024-02-29T16:30:02+00:00','2024-02-29T16:32:02+00:00',
     'timeout',NULL,0,'PRIVATE-output','2024-02-29T16:32:03+00:00'),
    (2,'PRIVATE-ok','PRIVATE-command','PRIVATE.example.test','PRIVATE-user','/PRIVATE-dir',60,'PRIVATE-service',
     '2026-12-01T14:30:00+05:30','2026-12-01T09:00:00+00:00','2026-12-01T09:00:04+00:00',
     'success',0,0,'PRIVATE-output','2026-12-01T09:00:06+00:00'),
    (3,'PRIVATE-bad','PRIVATE-command','PRIVATE.example.test','PRIVATE-user','/PRIVATE-dir',60,'PRIVATE-service',
     '2026-12-02T14:30:00+01:00','2026-12-02T13:40:00+00:00','2026-12-02T13:41:00+00:00',
     'exit-code',2,1,'PRIVATE-output','2026-12-02T13:41:02+00:00'),
    (4,'PRIVATE-unknown','PRIVATE-command','PRIVATE.example.test','PRIVATE-user','/PRIVATE-dir',NULL,'PRIVATE-service',
     '2026-12-02T14:30:00+01:00',NULL,NULL,
     'unknown',NULL,0,'PRIVATE-output','2026-12-02T13:31:00+00:00');
