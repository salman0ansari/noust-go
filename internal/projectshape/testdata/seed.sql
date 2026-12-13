-- Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Synthetic owner IDs from internal/edit/testdata/metadata.sql. Two teams
-- have a shop; east deliberately has no project named default.
INSERT INTO teams VALUES (1,'default','Default',100.25,'PRIVATE'),(2,'east','East',101.5,'PRIVATE');
INSERT INTO projects VALUES
  (10,1,'default','Root',110,'PRIVATE'),
  (11,1,'shop','Main Shop',111,'PRIVATE'),
  (12,2,'shop','East Shop',112,'PRIVATE');
INSERT INTO environments VALUES
  (20,10,'production','Root Production',120,'PRIVATE'),
  (21,11,'production','Main Production',121,'PRIVATE'),
  (22,12,'production','East Production',122,'PRIVATE');
