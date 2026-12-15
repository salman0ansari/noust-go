# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Test oracle only: pinned Python fresh bootstrap + explicit app placement change and reversal."""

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
    raise SystemExit("Use python -IB internal/freshschema/testdata/move/generate.py src")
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
sys.pycache_prefix = str(src / ".move-unused-bytecode")
assert not Path(sys.pycache_prefix).exists()
sys.path.insert(0, str(src))
from noust.core import store
from noust.core.teams import ownership, repository
from noust.core.teams.scope import Scope

assert Path(store.__file__).resolve() == src / "noust/core/store.py"
assert Path(repository.__file__).resolve() == src / "noust/core/teams/repository.py"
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


APP = "shop.example.test"
PREVIEW = "preview.example.test"
OTHER = "other.example.test"
CHILD = "child.example.test"
ALIAS = "alias.example.test"
ORIGIN = ("default", "shop", "staging")
SAME_PROJECT = ("default", "shop", "production")
OTHER_PROJECT = ("default", "default", "production")
ORIGIN_IDS = (1, 2, 3)
OWNED = ("apps", "sites", "databases", "backup_schedules")
PLACEMENT = ("team_id", "project_id", "environment_id")


def seed(fixture, teams):
    project = teams.create_project("default", "shop", slug="shop", created_by=None)
    stage = teams.create_environment("default", "shop", "staging", slug="staging", created_by=None)
    assert (project.team_id, project.id, stage.id) == ORIGIN_IDS
    for i, (name, parent) in enumerate(
        ((APP, None), (PREVIEW, APP), (OTHER, None), (CHILD, PREVIEW)), 1
    ):
        pair = (1, 1) if name == OTHER else (2, 3)
        with ownership.ownership_target(*pair):
            app = fixture.create_app(store.App(
                domain=name, app_type="static", is_static=True, ssl_enabled=False,
                preview_parent=parent,
            ))
        assert app.id == i and ownership.bound_target() is None
        # Site names deliberately differ from app names. Their FK is decisive.
        site = fixture.create_site(store.Site(app_id=i, domain="site-" + name))
        db = fixture.create_database(store.Database(app_id=i, name=f"db{i}", engine="sqlite"))
        schedule = fixture.save_backup_schedule(store.BackupScheduleRecord(name, "daily"))
        assert site.id == db.id == i and site.app_id == db.app_id == i
        assert all((r.project_id, r.environment_id) == pair for r in (app, site, db, schedule))
        assert all(row.created_at == row.updated_at == "2026-01-02T03:04:05.123456"
                   for row in (app, site, db))
        assert schedule.created_at == schedule.updated_at == "2026-01-02T03:04:05+00:00"
        (primary,) = fixture.list_domains(name)
        assert primary.id == primary.app_id == i and primary.domain == name
        assert primary.kind == "primary" and primary.created_at == schedule.created_at
    alias = fixture.add_domain(APP, ALIAS, "alias")
    assert alias.id == 5 and alias.app_id == 1
    fixture.save_backup_schedule(store.BackupScheduleRecord(
        ALIAS, "daily", project_id=2, environment_id=3,
    ))
    assert not fixture.db.in_transaction
    for table in ("accounts", "account_roles", "team_members", "access_bindings"):
        assert not fixture.db.execute(f"SELECT 1 FROM {table} LIMIT 1").fetchone()


def rows(db):
    tables = (*OWNED, "domains", "teams", "projects", "environments", "sqlite_sequence")
    return {name: [dict(row) for row in db.execute(f"SELECT * FROM {name} ORDER BY rowid")]
            for name in tables}


def verify(db, initial, destination):
    # Independently specify the exact rows by stable identity. Do not
    # regenerate expected effects by replaying the move's SQL predicates.
    actual = rows(db)
    for table, saved in initial.items():
        expected = [row.copy() for row in saved]
        if table in OWNED:
            schedules = table == "backup_schedules"
            key = "app_domain" if schedules else "id"
            moving = (APP, PREVIEW) if schedules else (1, 2)
            assert len(saved) == (5 if schedules else 4)
            assert tuple(row[key] for row in saved[:2]) == moving
            for row in expected[:2]:
                row.update(project_id=destination[1], environment_id=destination[2])
            # A pair of apparently correct integer fields is not enough:
            # require one matching team, project and environment for every row.
            joined = db.execute(f"""
                SELECT t.id, p.id, e.id FROM {table} AS r
                JOIN projects p ON p.id=r.project_id JOIN teams t ON t.id=p.team_id
                JOIN environments e ON e.id=r.environment_id AND e.project_id=p.id
                ORDER BY r.rowid
            """)
            owners = [destination, destination, (1, 1, 1), ORIGIN_IDS]
            if schedules:
                owners.append(ORIGIN_IDS)
            assert [tuple(row) for row in joined] == owners
        # This includes all timestamps, IDs, statuses, domain rows and the
        # grandchild, unrelated owner and alias schedule canaries.
        assert actual[table] == expected
    assert not db.in_transaction and not db.execute("PRAGMA foreign_key_check").fetchall()


def move(teams, domain, destination, scope=None, authorize=None):
    team, project, environment = destination
    return teams.move_app_to(
        Scope.everything() if scope is None else scope, domain,
        team=team, project=project, environment=environment, authorize=authorize,
    )


def round_trip(fixture, teams, destination, initial):
    db = fixture.db
    start = db.total_changes
    observed = []
    writes = set()

    def audit(op, table, field, *_):
        if op == sqlite3.SQLITE_UPDATE:
            writes.add((table, field))
        return sqlite3.SQLITE_OK

    def check(target):
        observed.append((target.team_id, target.project_id, target.environment_id))

    db.set_authorizer(audit)
    try:
        forward = move(teams, APP, destination, authorize=check)
        (target,) = observed
        assert target == ((1, 2, 2) if destination == SAME_PROJECT else (1, 1, 1))
        assert forward.domain == APP
        assert (forward.team, forward.project, forward.environment) == destination
        assert forward.moved == dict.fromkeys(OWNED, 2) and db.total_changes == start + 8
        assert writes == {(t, k) for t in OWNED for k in PLACEMENT[1:]}
        verify(db, initial, target)
        writes.clear()
        reverse = move(teams, APP, ORIGIN, authorize=check)
        assert observed == [target, ORIGIN_IDS]
        assert reverse.domain == APP
        assert (reverse.team, reverse.project, reverse.environment) == ORIGIN
        assert reverse.moved == forward.moved and db.total_changes == start + 16
        assert writes == {(t, k) for t in OWNED for k in PLACEMENT[1:]}
        verify(db, initial, ORIGIN_IDS)
        assert rows(db) == initial
    finally:
        db.set_authorizer(None)
    return {
        "from": dict(zip(PLACEMENT, ORIGIN_IDS, strict=True)),
        "to": dict(zip(PLACEMENT, target, strict=True)),
        "moved": forward.moved, "undone": reverse.moved, "restored": True,
    }


def case(domain, destination):
    team, project, environment = destination
    result = dict(domain=domain, team=team, project=project, environment=environment)
    with fresh() as (fixture, teams):
        seed(fixture, teams)
        db = fixture.db
        baseline = rows(db)
        verify(db, baseline, ORIGIN_IDS)
        if domain == APP and destination in (SAME_PROJECT, OTHER_PROJECT):
            result["outcome"] = "restored"
            result["record"] = round_trip(fixture, teams, destination, baseline)
        else:
            expected = (repository.TeamNotFoundError if domain == APP
                        else repository.ResourceNotFoundError)
            with refused(db, expected):
                move(teams, domain, destination)
            result["outcome"] = "missing"
    return result


@contextmanager
def refused(db, expected, changed=0):
    start = db.total_changes
    before = rows(db)
    try:
        yield
    except expected as exc:
        if expected is sqlite3.DatabaseError:
            assert exc.sqlite_errorcode == sqlite3.SQLITE_AUTH
    else:
        raise AssertionError("expected a refusal")
    assert not db.in_transaction and rows(db) == before
    # total_changes also counts writes rolled back after a later failure.
    assert db.total_changes == start + changed


def extra_checks():
    with fresh() as (fixture, teams):
        seed(fixture, teams)
        db = fixture.db
        with refused(db, repository.ResourceNotFoundError):
            move(teams, APP, SAME_PROJECT, scope=Scope.nothing())

        def denied(target):
            assert (target.team_id, target.project_id, target.environment_id) == (1, 1, 1)
            raise PermissionError

        with refused(db, PermissionError):
            move(teams, APP, OTHER_PROJECT, authorize=denied)
        with refused(db, repository.TeamConflictError):
            teams.move_app(APP, 1, 3)  # Environment 3 belongs to project 2.

    # Reject each of the four UPDATEs separately, on each leg. Verify
    # rollback to the state immediately before that leg, then retry it.
    for reverse in (False, True):
        for index, table in enumerate(OWNED):
            with fresh() as (fixture, teams):
                seed(fixture, teams)
                db = fixture.db
                initial = rows(db)
                if reverse:
                    move(teams, APP, OTHER_PROJECT)
                    verify(db, initial, (1, 1, 1))
                destination = ORIGIN if reverse else OTHER_PROJECT

                def deny_table(op, name, *_, blocked=table):
                    if op == sqlite3.SQLITE_UPDATE and name == blocked:
                        return sqlite3.SQLITE_DENY
                    return sqlite3.SQLITE_OK

                db.set_authorizer(deny_table)
                try:
                    with refused(db, sqlite3.DatabaseError, changed=2 * index):
                        move(teams, APP, destination)
                finally:
                    db.set_authorizer(None)
                assert move(teams, APP, destination).moved == dict.fromkeys(OWNED, 2)
                if not reverse:
                    verify(db, initial, (1, 1, 1))
                    move(teams, APP, ORIGIN)
                verify(db, initial, ORIGIN_IDS)


cases = [
    case(APP, SAME_PROJECT),
    case(APP, OTHER_PROJECT),
    case("absent.example.test", SAME_PROJECT),
    case(APP, ("missing", "shop", "production")),
    case(APP, ("default", "missing", "production")),
    case(APP, ("default", "shop", "missing")),
]
assert [item["outcome"] for item in cases] == ["restored"] * 2 + ["missing"] * 4
extra_checks()
print(json.dumps({"source": SOURCE, "cases": cases}, indent=2))
