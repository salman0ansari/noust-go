-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Overlay after snapshot.sql, organization.sql and domains.sql.
-- Only names and methods are needed. Other text is a redaction canary.
CREATE TABLE app_container (
  app_id INTEGER PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
  method TEXT NOT NULL, image TEXT, registry_server TEXT,
  registry_secret TEXT, build_args TEXT, command TEXT
);
INSERT INTO apps (id,domain,app_type,app_path,project_id,environment_id,created_at) VALUES
  (10,'stack.example.test','docker-compose','/srv/stack',1,1,'2026-01-04T00:00:00'),
  (11,'image.example.test','container','/srv/image',9,12,'2026-01-05T00:00:00'),
  (12,'rail.example.test','container','/srv/rail',1,1,'2026-01-06T00:00:00'),
  (13,'build.example.test','container','/srv/build',1,1,'2026-01-07T00:00:00'),
  (14,'oldbuild.example.test','container','/srv/oldbuild',1,1,'2026-01-08T00:00:00'),
  (15,'adopted.example.test','adopted','/srv/adopted',1,1,'2026-01-09T00:00:00'),
  (16,'unknown.example.test','unknown','/srv/unknown',1,1,'2026-01-10T00:00:00'),
  (17,'crossed.example.test','python','/srv/crossed',9,1,'2026-01-11T00:00:00');
INSERT INTO app_container VALUES
  (11,'image','PRIVATE/hidden:tag','PRIVATE','PRIVATE','PRIVATE','PRIVATE'),
  (12,'railpack',NULL,NULL,NULL,'PRIVATE','PRIVATE'),
  (13,'dockerfile',NULL,NULL,NULL,'PRIVATE','PRIVATE');
