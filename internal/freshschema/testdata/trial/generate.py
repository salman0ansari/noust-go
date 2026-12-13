# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Test oracle only: pinned Python fresh bootstrap + static app metadata."""

import hashlib
import json
import os
import sqlite3
import sys
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
PYTHON_SHA256 = "a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52"
SCHEMA_SHA256 = "08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3"

if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("Use python -IB internal/freshschema/testdata/trial/generate.py src")
src = Path(sys.argv[1]).resolve(strict=True)


def offline(event, args):
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.spawn", "os.fork", "os.system")):
        raise RuntimeError("unexpected external operation")
    write_flags = os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND
    if event == "open" and args[2] & write_flags:
        raise RuntimeError("unexpected file write")
    if event == "sqlite3.connect" and args[0] != ":memory:":
        raise RuntimeError("unexpected database")


sys.addaudithook(offline)
# Check the full Python module set, not just the direct imports. Ignore
# stale bytecode by using a nonexistent cache prefix with -B.
digest = hashlib.sha256()
for path in sorted((src / "noust").rglob("*.py")):
    assert not path.is_symlink()
    name = path.relative_to(src).as_posix()
    digest.update(name.encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
assert digest.hexdigest() == PYTHON_SHA256
sys.pycache_prefix = str(src / ".trial-unused-bytecode")
assert not Path(sys.pycache_prefix).exists()
sys.path.insert(0, str(src))
from noust.core import store
from noust.core.exceptions import ValidationError
from noust.core.teams import ownership, repository
from noust.core.teams.scope import Scope

assert Path(store.__file__).resolve() == src / "noust/core/store.py"
assert store.SCHEMA_VERSION == 18


class MemoryStore(store.NoustStore):
    """Replace filesystem construction and lookup only; keep both transactions."""

    def __init__(self, db):
        self.db = db

    def _get_connection(self):
        return self.db


class Clock(datetime):
    @classmethod
    def now(cls, tz=None):
        return cls(2026, 1, 2, 3, 4, 5, 123456, tzinfo=tz)


@contextmanager
def fresh():
    db = sqlite3.connect(":memory:", isolation_level="DEFERRED", cached_statements=0)
    try:
        db.row_factory = sqlite3.Row
        db.executescript(
            "PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"
        )
        assert db.execute("PRAGMA foreign_keys").fetchone()[0] == 1
        fixture = MemoryStore(db)
        with patch("time.time", return_value=1740000000.125):
            assert fixture._create_fresh_schema()
        assert not db.in_transaction and db.total_changes == 10
        assert db.execute("SELECT version FROM schema_version").fetchone()[0] == 18
        catalogue = db.execute(
            "SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY rowid"
        )
        data = b"".join(v.encode() + b"\0" for row in catalogue for v in row)
        assert hashlib.sha256(data).hexdigest() == SCHEMA_SHA256
        stamp = Clock.now(timezone.utc).timestamp()
        with patch("time.time", return_value=stamp), patch.object(store, "datetime", Clock):
            yield fixture, repository.TeamStore(fixture)
        assert not db.in_transaction and not db.execute("PRAGMA foreign_key_check").fetchall()
        assert db.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
    finally:
        db.close()


def rows(db):
    return {
        name: [tuple(row) for row in db.execute(f"SELECT * FROM {name} ORDER BY rowid")]
        for name in ("teams", "projects", "environments", "apps", "domains", "sqlite_sequence")
    }


def resolve(teams, team, project, environment, scope=None):
    return teams.resolve_target(
        scope if scope is not None else Scope.everything(),
        team=team, project=project, environment=environment,
    )


def register(fixture, domain, project_id, environment_id):
    assert domain.endswith(".test") and fixture._checked_domain(domain) == domain
    app = store.App(domain=domain, app_type="static", is_static=True, ssl_enabled=False)
    with ownership.ownership_target(project_id, environment_id):
        fixture.create_app(app)
    assert ownership.bound_target() is None
    saved = fixture.get_app(domain)
    (primary,) = fixture.list_domains(domain)
    assert saved.id == app.id == primary.app_id and primary.domain == domain
    assert saved.project_id == project_id and saved.environment_id == environment_id
    return saved, primary


def created(fixture, teams, team, project, environment, domain, p):
    db = fixture.db
    production = teams.require_environment(team, project, "production")
    assert production.name == "Production" and production.project_id == p.id
    if environment != "production":
        teams.create_environment(team, project, environment, slug=environment, created_by=None)
    owner = resolve(teams, team, project, environment)
    e = teams.require_environment(team, project, environment)
    assert owner.team_id == p.team_id == teams.require_team(team).id
    assert owner.project_id == p.id == e.project_id and owner.environment_id == e.id
    assert p.name == project and e.name == ("Production" if e.id == production.id else environment)
    for item in (p, production, e):
        assert item.created_at == Clock.now(timezone.utc).timestamp() and item.created_by is None

    app, primary = register(fixture, domain, p.id, e.id)
    actual = dict(db.execute("SELECT * FROM apps").fetchone())
    assert {k: v for k, v in actual.items() if v is not None} == {
        "id": 1, "domain": domain, "app_type": "static", "source": "", "app_path": "",
        "webserver": "nginx", "ssl_enabled": 0, "status": "unknown", "is_static": 1,
        "env_vars": "{}", "layout": "inplace", "keep_releases": 5, "persistent_paths": "[]",
        "zero_downtime": 0, "env_secret_marks": "{}", "created_at": "2026-01-02T03:04:05.123456",
        "updated_at": "2026-01-02T03:04:05.123456", "backup_before_update": 1,
        "project_id": p.id, "environment_id": e.id,
    }
    assert dict(db.execute("SELECT * FROM domains").fetchone()) == {
        "id": 1, "app_id": app.id, "domain": domain, "kind": "primary",
        "created_at": "2026-01-02T03:04:05+00:00", "port": None,
        "enabled": 1, "certificate": "shared",
    }
    extra = e.id != production.id
    assert db.total_changes == 14 + int(extra)
    assert dict(db.execute("SELECT name, seq FROM sqlite_sequence")) == {
        "teams": 1, "projects": 2, "environments": 2 + int(extra), "apps": 1, "domains": 1,
    }
    return {
        "team_id": owner.team_id, "project_id": owner.project_id, "production_id": production.id,
        "environment_id": owner.environment_id, "app_id": app.id, "primary_id": primary.id,
        "additional_environment": extra, "primary_enabled": bool(primary.enabled),
        "ssl_enabled": bool(app.ssl_enabled), "deployed": app.deployed_at is not None,
        "app_type": app.app_type, "stored_status": app.status,
    }


def trial(team, project, environment, domain):
    result = dict(team=team, project=project, environment=environment, domain=domain)
    with fresh() as (fixture, teams):
        before = rows(fixture.db)
        try:
            p = teams.create_project(team, project, slug=project, created_by=None)
        except repository.TeamNotFoundError:
            result["outcome"] = "missing"
        except repository.TeamConflictError:
            result["outcome"] = "duplicate"
        else:
            result["outcome"] = "created"
            result["record"] = created(fixture, teams, team, project, environment, domain, p)
        after = rows(fixture.db)
        if "record" in result:
            for key in ("teams", "projects", "environments"):
                assert before[key] == after[key][:len(before[key])]
        else:
            assert before == after and fixture.db.total_changes == 10
    return result


@contextmanager
def refused(db, kind, code=None):
    before = rows(db)
    try:
        yield
    except kind as exc:
        if code is not None:
            assert exc.sqlite_errorcode == code
    else:
        raise AssertionError("expected refusal")
    assert not db.in_transaction and rows(db) == before and ownership.bound_target() is None


@contextmanager
def deny_second(db, table):
    # Deny the second INSERT, not the first. total_changes includes rolled
    # back operations, so the +1 also proves that the first write ran.
    changes = db.total_changes
    db.set_authorizer(lambda op, name, *_: sqlite3.SQLITE_DENY
                      if op == sqlite3.SQLITE_INSERT and name == table else sqlite3.SQLITE_OK)
    try:
        with refused(db, sqlite3.DatabaseError, sqlite3.SQLITE_AUTH):
            yield
    finally:
        db.set_authorizer(None)
    assert db.total_changes == changes + 1


def additional_checks():
    with fresh() as (fixture, teams):
        db = fixture.db
        with deny_second(db, "environments"):
            teams.create_project("default", "shop", slug="shop")
        project = teams.create_project("default", "shop", slug="shop")
        production = teams.require_environment("default", "shop", "production")
        assert (project.id, production.id) == (2, 2)
        with deny_second(db, "domains"):
            register(fixture, "retry.test", project.id, production.id)
        app, primary = register(fixture, "retry.test", project.id, production.id)
        assert (app.id, primary.id) == (1, 1)

    with fresh() as (fixture, teams):
        db = fixture.db
        teams.create_team("east", slug="east")
        teams.create_project("default", "shop", slug="shop")
        teams.create_environment("default", "shop", "staging", slug="staging")
        with refused(db, repository.TeamNotFoundError):
            resolve(teams, "east", "shop", "production")
        teams.create_project("east", "shop", slug="shop")
        with refused(db, repository.TeamNotFoundError):
            resolve(teams, "east", "shop", "staging")
        teams.create_environment("east", "shop", "staging", slug="staging")
        with refused(db, repository.TeamNotFoundError):
            resolve(teams, "east", "shop", "staging", Scope.nothing())
        left, right = [resolve(teams, name, "shop", "staging") for name in ("default", "east")]
        assert left.team_id != right.team_id and left.project_id != right.project_id
        assert left.environment_id != right.environment_id
        with refused(db, repository.TeamConflictError):
            teams.create_project("east", "shop", slug="shop")
        with refused(db, repository.TeamConflictError):
            teams.create_environment("east", "shop", "staging", slug="staging")
        with refused(db, sqlite3.IntegrityError, sqlite3.SQLITE_CONSTRAINT_TRIGGER):
            register(fixture, "mismatch.test", left.project_id, right.environment_id)
        register(fixture, "same.test", left.project_id, left.environment_id)
        with refused(db, store.DomainConflictError):
            register(fixture, "same.test", right.project_id, right.environment_id)
        with refused(db, ValidationError):
            teams.create_project("east", "bad", slug="bad/slug")
        with refused(db, store.DomainError):
            fixture._checked_domain("not/a.test")


cases = [
    trial("default", "shop", "production", "shop.example.test"),
    trial("default", "shop", "staging", "shop.example.test"),
    trial("default", "a", "9", "x.test"),
    trial("default", "p" * 40, "e" * 40, "a" * 63 + ".example.test"),
    trial("absent", "shop", "staging", "absent.test"),
    trial("default", "default", "production", "duplicate.test"),
]
assert [case["outcome"] for case in cases] == ["created"] * 4 + ["missing", "duplicate"]
additional_checks()
print(json.dumps({"source": SOURCE, "cases": cases}, indent=2))
