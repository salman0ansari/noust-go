# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Test only: pinned 4.3.0 store + synthetic :memory: owners -> JSON on stdout."""

import hashlib
import json
import os
import sqlite3
import sys
from datetime import datetime
from pathlib import Path

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("Run python -IB internal/appshape/testdata/oracle.py src")
SRC = Path(sys.argv[1]).resolve(strict=True)
OWNERS = Path(__file__).resolve().parents[2] / "projectshape" / "testdata"


def offline(event, args):
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.spawn", "os.fork", "os.system")):
        raise RuntimeError("unexpected external operation")
    if event == "open" and args[2] & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND):
        raise RuntimeError("unexpected file write")
    if event == "sqlite3.connect" and args[0] != ":memory:":
        raise RuntimeError("unexpected database")


sys.addaudithook(offline)
for path, digest in {
    "core/store.py": "6cdb922baa4895728419257cfdc4830a1fbe3182cc4b1dba221bae3011918b83",
    "core/schema_v13.py": "cfbc554cb0bf288e3f7ad2beafcdaf59125b66ec628115f81dfbd6adfc0ecc39",
    "core/schema_v14.py": "563e51793cbc6dc5486bd44a76810ff7cb7e891c5273c4397ca1b2f07d657dac",
    "core/teams/repository.py": "b997fd63c3b8849c4657afc9731cf12e2c499d482d50c4f0b3722034d9c8d102",
    "core/teams/ownership.py": "9501fef9e542d259567189f21ea26fa6a3c7add70932de73957735855bb41873",
    "validators/domain.py": "e665c762efce6003d83cbfa8d41682aab570d435bd6d99ecd819d523a2bb7500",
}.items():
    assert hashlib.sha256((SRC / "noust" / path).read_bytes()).hexdigest() == digest
sys.path.insert(0, str(SRC))
from noust.core import schema_v13, schema_v14, store
from noust.core.teams import ownership, repository
from noust.core.teams.scope import Scope

assert Path(store.__file__).resolve() == SRC / "noust/core/store.py"
assert store.SCHEMA_VERSION == 18
db = sqlite3.connect(":memory:", cached_statements=0)
db.row_factory = sqlite3.Row
db.executescript("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY;")
for name in ("owners.sql", "seed.sql"):
    db.executescript((OWNERS / name).read_text())
start = store.SCHEMA_SQL.index("CREATE TABLE IF NOT EXISTS apps (")
db.execute(store.SCHEMA_SQL[start : store.SCHEMA_SQL.index("\n);", start) + 3])
db.executescript(store.DOMAINS_SCHEMA_SQL)
for columns in (schema_v13.APPS_COLUMNS, schema_v14.TEAMS_COLUMNS,
                schema_v14.NETWORK_COLUMNS, schema_v14.CERTS_COLUMNS):
    for table, column, definition in columns:
        if table in ("apps", "domains"):
            db.execute(f"ALTER TABLE {table} ADD COLUMN {column} {definition}")


class Fixture:
    """Inject just the transaction and owner lookup; no store path or initializer."""

    _transaction = store.NoustStore._transaction
    domain_owner = store.NoustStore.domain_owner
    conflict = staticmethod(store.NoustStore.conflict)

    def _get_connection(self):
        return db


class Clock(datetime):
    step = 0

    @classmethod
    def now(cls, tz=None):
        return cls(2026, 1, 2, 3, 4, cls.step, 123456, tzinfo=tz)


store.datetime = Clock
fixture = Fixture()
teams = repository.TeamStore(fixture)
records = []
for raw, team, project in ((" Shop.Example.Test ", " EAST ", "SHOP"),
                           ("docs.example.test", "default", "shop"),
                           ("root.test", "default", "default")):
    Clock.step += 1
    domain = store.NoustStore._checked_domain(raw)
    target = teams.resolve_target(Scope.everything(), team=team, project=project,
                                  environment="production")
    p = teams.require_project(team, project)
    e = teams.require_environment(team, project, "production")
    app = store.App(domain=domain, app_type="static", is_static=True, ssl_enabled=False)
    with ownership.ownership_target(target.project_id, target.environment_id):
        store.NoustStore.create_app(fixture, app)
    saved = store.NoustStore.get_app(fixture, domain)
    (primary,) = store.NoustStore.list_domains(fixture, domain)
    assert primary.id and primary.app_id == saved.id and primary.port is None
    assert saved.created_at == saved.updated_at and primary.created_at.endswith("+00:00")
    assert all(getattr(saved, k) is None for k in (
        "branch", "follow_tags", "port", "deployed_at", "active_color", "preview_parent",
        "memory_max_mb", "cpu_quota_percent", "tasks_max", "health_path", "health_expect",
        "health_timeout"))
    row = {k: getattr(saved, k) for k in ("domain", "app_type", "source", "app_path",
                                          "layout", "keep_releases", "status", "project_id",
                                          "environment_id")}
    row.update({k: bool(getattr(saved, k)) for k in (
        "is_static", "ssl_enabled", "zero_downtime", "backup_before_update")})
    row["primary"] = {k: getattr(primary, k) for k in ("kind", "domain", "enabled", "certificate")}
    records.append({
        "args": ["app", "create", raw, "--team", team, "--project", project,
                 "--environment", "production", "--type", "static"],
        "owner": {"team": p.team, "project": p.slug, "environment": e.slug,
                  "team_id": target.team_id, "project_id": target.project_id,
                  "environment_id": target.environment_id, "project_team_id": p.team_id,
                  "environment_project_id": e.project_id},
        "app_id": saved.id, "primary_id": primary.id, "created_at": saved.created_at,
        "primary_created_at": primary.created_at, "record": row,
    })

order = [a.domain for a in store.NoustStore.list_apps(fixture)]
try:
    teams.resolve_target(Scope.everything(), team="east", project="default", environment="production")
except repository.TeamNotFoundError:
    pass
else:
    raise AssertionError("selected a project from another team")

# Fail the second insert. Neither a new app nor a consumed ID may remain.
before = list(db.iterdump())
db.set_authorizer(lambda op, table, *_: sqlite3.SQLITE_DENY
                  if op == sqlite3.SQLITE_INSERT and table == "domains" else sqlite3.SQLITE_OK)
try:
    with ownership.ownership_target(11, 21):
        store.NoustStore.create_app(fixture, store.App(domain="aborted.test", app_type="static",
                                                       is_static=True, ssl_enabled=False))
except sqlite3.DatabaseError:
    pass
else:
    raise AssertionError("unexpected primary insertion")
finally:
    db.set_authorizer(None)
assert not db.in_transaction and before == list(db.iterdump())
# Test alias, redirect and a legacy app whose primary is absent, without
# changing the fixture projection used by the Go reader.
db.execute("INSERT INTO domains(app_id,domain,kind,enabled) VALUES(1,'old.test','alias',0)")
db.execute("INSERT INTO domains(app_id,domain,kind) VALUES(2,'moved.test','redirect')")
db.execute("INSERT INTO apps(domain,app_path,project_id,environment_id) VALUES('legacy.test','',10,20)")
db.commit()
conflicts = []
for name in ("root.test", "old.test", "moved.test", "legacy.test"):
    try:
        store.NoustStore.create_app(fixture, store.App(domain=name, app_type="static", is_static=True))
    except store.DomainConflictError:
        conflicts.append(name)
assert len(conflicts) == 4
assert not db.execute("PRAGMA foreign_key_check").fetchall()
db.close()
print(json.dumps({"source": SOURCE, "created": records, "order": order,
                  "conflicts": conflicts}, indent=2))
