-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Add to internal/state/testdata/snapshot.sql before closing the fixture.
-- Repeated project slugs across teams must never collapse into one owner.
INSERT INTO teams (id,slug,name,created_at,created_by) VALUES (7,'east','East',456,'cli');
INSERT INTO projects (id,team_id,slug,name) VALUES (9,7,'shop','East Shop');
INSERT INTO environments (id,project_id,slug,name) VALUES (12,9,'production','Production');
UPDATE apps SET project_id=9,environment_id=12 WHERE id=1;
UPDATE apps SET source='https://PRIVATE@git.example.test/shop?key=PRIVATE',branch='main',
 status='running', deployed_at='2026-01-03T10:00:00Z', ssl_enabled=0, env_vars='PRIVATE',
 webhook_secret='PRIVATE' WHERE id=2;
UPDATE services SET command='PRIVATE',environment='PRIVATE';
UPDATE deployments SET error='PRIVATE',warnings='PRIVATE',log_path='PRIVATE',
 certificate_output='PRIVATE',commit_message='PRIVATE',snapshot_backup='PRIVATE';

CREATE TABLE sites (id INTEGER PRIMARY KEY, app_id INTEGER, project_id INTEGER,
 environment_id INTEGER, webserver TEXT, ssl_enabled INTEGER, config_path TEXT, ssl_key TEXT);
INSERT INTO sites VALUES (1,2,1,1,'nginx',1,'/etc/nginx/site.conf','PRIVATE');
CREATE TABLE databases (id INTEGER PRIMARY KEY, app_id INTEGER, project_id INTEGER,
 environment_id INTEGER, engine TEXT, name TEXT, created_at TEXT, password TEXT);
INSERT INTO databases VALUES
 (1,2,1,1,'mysql','legacy','2026-01-01','PRIVATE'),
 (2,2,1,1,'postgresql','shop','2026-02-01','PRIVATE');
CREATE TABLE backup_schedules (id INTEGER PRIMARY KEY, project_id INTEGER, environment_id INTEGER);
INSERT INTO backup_schedules VALUES (1,9,12);
CREATE TABLE team_members (team_id INTEGER, account_id INTEGER);
INSERT INTO team_members VALUES (1,42), (1,47);
