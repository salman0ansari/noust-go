-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic v18 notification ledger. No destination or credential is real.
CREATE TABLE notification_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    notification_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    code TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL,
    channel_type TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('retrying', 'held', 'sent', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    next_attempt_at REAL,
    last_error TEXT,
    payload TEXT,
    held_for TEXT
);
CREATE INDEX idx_notification_deliveries_due ON notification_deliveries(state, next_attempt_at);
CREATE INDEX idx_notification_deliveries_created ON notification_deliveries(created_at);
-- Deliberately not in creation-time order. The API orders by descending ID.
INSERT INTO notification_deliveries VALUES
    (1,'PRIVATE-id','PRIVATE-kind','PRIVATE-code','PRIVATE-subject','ops-a','PRIVATE-type',
     'sent',1,109.25,110,NULL,NULL,NULL,NULL),
    (2,'PRIVATE-id','PRIVATE-kind','PRIVATE-code','PRIVATE-subject','ops_b','PRIVATE-type',
     'failed',6,101,106,NULL,'PRIVATE-error','{"message":"PRIVATE-payload"}',NULL),
    (3,'PRIVATE-id','PRIVATE-kind','PRIVATE-code','PRIVATE-subject','ops_b','PRIVATE-type',
     'held',0,102,102,150,NULL,'{"destination":"PRIVATE@example.test"}','quiet'),
    (4,'PRIVATE-id','PRIVATE-kind','PRIVATE-code','PRIVATE-subject','ops-a','PRIVATE-type',
     'retrying',2,103,106.75,160.5,'PRIVATE-error','{"message":"PRIVATE-payload"}',NULL);
