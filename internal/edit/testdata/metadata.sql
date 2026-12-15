-- Copyright (c) 2024-2026 Yago López Prado
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- In-memory transaction fixture, not a production schema or migration.
CREATE TABLE apps(id INTEGER PRIMARY KEY, domain TEXT NOT NULL UNIQUE, env_vars TEXT);
CREATE TABLE app_tags(
  app_id INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY(app_id,tag)
);
CREATE TABLE teams(id INTEGER PRIMARY KEY, slug TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL, created_at REAL NOT NULL, created_by TEXT);
CREATE TABLE projects(id INTEGER PRIMARY KEY, team_id INTEGER NOT NULL REFERENCES teams(id),
  slug TEXT NOT NULL, name TEXT NOT NULL, created_at REAL NOT NULL, created_by TEXT,
  UNIQUE(team_id,slug));
CREATE TABLE environments(id INTEGER PRIMARY KEY, project_id INTEGER NOT NULL REFERENCES projects(id),
  slug TEXT NOT NULL, name TEXT NOT NULL, created_at REAL NOT NULL, created_by TEXT,
  UNIQUE(project_id,slug));
INSERT INTO apps VALUES (1,'shop.example.test','PRIVATE'),(2,'api.example.test','PRIVATE');
INSERT INTO app_tags VALUES (1,'prod','old'),(1,'eu','old'),(2,'prod','unchanged');
INSERT INTO teams VALUES (1,'default','Default',100.25,'PRIVATE'),(2,'east','East',101.5,'PRIVATE');
INSERT INTO projects VALUES
  (10,1,'default','Root',110,'PRIVATE'),
  (11,1,'shop','Main Shop',111,'PRIVATE'),
  (12,2,'shop','East Shop',112,'PRIVATE');
INSERT INTO environments VALUES
  (20,10,'production','Root Production',120,'PRIVATE'),
  (21,11,'production','Main Production',121,'PRIVATE'),
  (22,12,'production','East Production',122,'PRIVATE');
