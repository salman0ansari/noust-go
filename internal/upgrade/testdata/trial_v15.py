# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Test-only oracle. Run python -IB trial_v15.py PINNED_SRC > trial_v15.sql."""

import hashlib
import json
import os
import sqlite3
import sys
from pathlib import Path
from unittest.mock import patch

PIN = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("use python -IB trial_v15.py PINNED_SRC")
src = Path(sys.argv[1]).resolve(strict=True)


def offline(event, args):
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.spawn", "os.fork", "os.system")):
        raise RuntimeError("unexpected external operation")
    if event == "open" and args[2] & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND):
        raise RuntimeError("unexpected file write")
    if event == "sqlite3.connect" and args[0] != ":memory:":
        raise RuntimeError("unexpected database")


sys.addaudithook(offline)
digest = hashlib.sha256()
for path in sorted((src / "noust").rglob("*.py")):
    assert not path.is_symlink()
    digest.update(path.relative_to(src).as_posix().encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
assert digest.hexdigest() == "a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52"
sys.pycache_prefix = str(src / ".v15-unused-bytecode")
assert not Path(sys.pycache_prefix).exists()
sys.path.insert(0, str(src))
from noust.core import schema_v12, schema_v13, store
from noust.core.access import roles_backfill

assert Path(store.__file__).resolve() == src / "noust/core/store.py" and store.SCHEMA_VERSION == 18


class MemoryStore(store.NoustStore):
    def __init__(self, db):
        self.db = db

    def _get_connection(self):
        return self.db

    def advance_until(self, start, next_table):
        # Interrupt the next version's first CREATE, not the version under test.
        def stop(op, name, *_):
            if op == sqlite3.SQLITE_CREATE_TABLE and name == next_table:
                return sqlite3.SQLITE_DENY
            return sqlite3.SQLITE_OK

        self.db.set_authorizer(stop)
        try:
            self._run_migrations(start)
            raise AssertionError("missed next version")
        except sqlite3.DatabaseError as exc:
            assert exc.sqlite_errorcode == sqlite3.SQLITE_AUTH
        finally:
            self.db.set_authorizer(None)
        assert not self.db.in_transaction


def catalogue(c, end, count, digest):
    assert [r[0] for r in c.execute("SELECT version FROM schema_version ORDER BY version")] == list(range(13, end + 1))
    assert not c.execute("PRAGMA foreign_key_check").fetchall()
    assert c.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
    objects = c.execute("SELECT type,name,tbl_name,coalesce(sql,'') FROM main.sqlite_schema ORDER BY rowid").fetchall()
    assert len(objects) == count
    assert sum(kind == "table" for kind, *_ in objects) == (143 if end == 15 else 158)
    assert sum(kind == "index" and bool(sql) for kind, _, _, sql in objects) == (51 if end == 15 else 56)
    edges = c.execute("SELECT count(*) FROM main.sqlite_schema s, pragma_foreign_key_list(s.name) WHERE s.type='table'")
    assert edges.fetchone()[0] == (83 if end == 15 else 85)
    assert hashlib.sha256(b"".join(s.encode() + b"\0" for r in objects for s in r)).hexdigest() == digest
    occupied = {"teams": 1, "projects": 1, "environments": 1, "schema_version": end - 12, "sqlite_sequence": 3}
    if end == 16:
        occupied["roles"] = 6
    for kind, table, _, _ in objects:
        if kind == "table":
            assert c.execute("SELECT count(*) FROM " + table).fetchone()[0] == occupied.get(table, 0)


def proof(split, role_hash):
    c = sqlite3.connect(":memory:", cached_statements=0)
    c.row_factory = sqlite3.Row
    c.executescript("PRAGMA foreign_keys=ON; PRAGMA temp_store=MEMORY; PRAGMA trusted_schema=OFF")
    fixture = MemoryStore(c)
    # DDL only from tests/test_teams_migration.py::create_v13_store.
    with fixture._ddl_transaction() as cursor:
        store._run_script(cursor, store.SCHEMA_SQL)
        schema_v12.apply_v12(cursor, store._run_script)
        schema_v13.apply_v13(cursor, store._run_script)
        cursor.execute("INSERT INTO schema_version(version) VALUES (13)")
    with patch("time.time", return_value=1740000000.125):
        fixture.advance_until(13, "roles")
        catalogue(c, 15, 310, "ed5e11897e907341b44b7b87d7421c7b7acbfda21f68ea52b28646725cf3f944")
        trace = []
        c.set_trace_callback(trace.append)
        with patch.object(roles_backfill, "roles_split_in_force", return_value=split) as control:
            fixture.advance_until(15, "account_dashboards")
            assert control.call_count == 1
        c.set_trace_callback(None)
        catalogue(c, 16, 343, "bcd9e4e5dcd207496d0d733b2f63e925458790e20deb0e2a1a66564d09f384db")
    rows = [list(r) for r in c.execute("SELECT * FROM roles ORDER BY rowid")]
    assert hashlib.sha256(json.dumps(rows, separators=(",", ":"), ensure_ascii=False).encode()).hexdigest() == role_hash
    c.close()
    return [s + ";" for s in trace if s.startswith(("INSERT OR IGNORE INTO roles (", "UPDATE roles SET "))]


plain = proof(False, "ff781fb45ca1b18114325afb2d4ff4d19b9373b400e0530ab554898f4730dd9f")
split = proof(True, "355755e75b82c1a8b1455dfce14bc6569edfcf5d3b365e9b78903a4a9ed08e44")
assert len(plain) == 6 and split[:-1] == plain and split[-1].startswith("UPDATE roles SET ")
print("-- Copyright (c) 2024-2026 Yago López Prado")
print("-- SPDX-License-Identifier: AGPL-3.0-or-later")
print("-- Empty-account fixture; roles_backfill.run_at_store at", PIN)
print(*plain, sep="\n")
print("-- split only")
print(split[-1])
