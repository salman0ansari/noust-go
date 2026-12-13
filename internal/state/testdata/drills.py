# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Synthetic, in-memory reference for the pinned 4.3.0 read-only CLI callback."""

import hashlib
import inspect
import json
import os
import sqlite3
import sys
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("Use python -IB internal/state/testdata/drills.py src")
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
digest = hashlib.sha256()
for path in sorted((src / "noust").rglob("*.py")):
    assert not path.is_symlink()
    digest.update(path.relative_to(src).as_posix().encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
assert digest.hexdigest() == "a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52"
sys.pycache_prefix = str(src / ".drills-unused-bytecode")
assert not Path(sys.pycache_prefix).exists()
sys.path.insert(0, str(src))
patch("socket.gethostname", return_value="oracle.test").start()
from noust.cli.commands import backup_drill
from noust.core import store
from noust.core.exceptions import DomainConflictError
from noust.core.restore_drills import DrillRecords, DrillReport, DrillStep
from noust.core.teams import ownership

assert Path(store.__file__).resolve() == src / "noust/core/store.py"
assert Path(backup_drill.__file__).resolve() == src / "noust/cli/commands/backup_drill.py"
assert store.SCHEMA_VERSION == 18


class Memory(store.NoustStore):
    def __init__(self, db):
        self.db = db

    def _get_connection(self):
        return self.db


def register(domain):
    with ownership.ownership_target(1, 1):
        return fixture.create_app(store.App(domain=domain, app_type="static", is_static=True))


def capture(domain, limit):
    # Invoke the real command body without Click startup, host configuration
    # or a schedule lookup. Discard the sentinel, steps, summary and backup_id.
    with patch.object(backup_drill, "DrillRecords", return_value=records), patch.object(
        backup_drill, "drill_days", return_value=-1
    ), patch.object(backup_drill.click, "echo") as emit:
        inspect.unwrap(backup_drill.drills_command.callback)(
            SimpleNamespace(json_output=True), domain, limit
        )
        emit.assert_called_once()
        payload = json.loads(emit.call_args.args[0])
    assert payload["drill_days"] == -1
    reports = records.list(domain, limit=limit)
    assert [report.to_dict() for report in reports] == payload["items"]
    result = []
    for row, report in zip(payload["items"], reports, strict=True):
        saved = db.execute("SELECT ok FROM restore_drills WHERE id=?", (report.id,)).fetchone()[0]
        assert row["ok"] == bool(saved)
        item = {key: row[key] for key in ("id", "domain", "trigger", "started_at", "finished_at")}
        item.update(recorded_ok=bool(saved), duration_seconds=report.duration_seconds)
        result.append(item)
    last = records.last_good(domain)
    return dict(domain=domain, items=result, last_ok_id=last.id if last else None,
                last_ok_at=last.finished_at if last else None)


app, other, idle = ("app.example.test", "other.example.test", "idle.example.test")
specs = [
    (app, "manual", True, "2026-01-08T00:00:00", "2026-01-08T00:00:06"),
    (app, "schedule", False, "2026-01-02T10:00:08", "2026-01-02T10:00:07"),
    (other, "manual", False, "2026-01-02T10:00:10", "2026-01-02T10:00:10"),
    (app, "schedule", True, "2026-01-03T02:59:58", "2026-01-03T03:00:05"),
    (app, "manual", False, "2026-01-03T03:01:00", "2026-01-03T03:01:01"),
]

db = sqlite3.connect(":memory:")
try:
    db.row_factory = sqlite3.Row
    db.executescript("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY")
    fixture = Memory(db)
    assert fixture._create_fresh_schema()
    first = register(app)
    register(other)
    register(idle)
    records = DrillRecords(fixture)
    for domain, trigger, ok, started, finished in specs:
        records.save(DrillReport(
            domain=domain, backup_id=None, trigger=trigger,
            started_at=started + "+00:00", finished_at=finished + "+00:00",
            steps=[DrillStep(name="archive", ok=ok, detail="fixture")],
        ))

    # A reused name does not imply that its current application did the drill.
    before = capture(app, 10)
    try:
        register(app)
    except DomainConflictError:
        pass
    else:
        raise AssertionError("duplicate application was accepted")
    assert fixture.delete_app(app)
    assert register(app).id != first.id
    assert not db.in_transaction and not db.execute("PRAGMA foreign_key_check").fetchall()
    db.execute("PRAGMA query_only=ON")
    assert capture(app, 10) == before
    cases = [dict(limit=n, history=capture(d, n))
             for d, n in [(app, 10), (app, 1), (other, 10), (idle, 10)]]
finally:
    db.close()
print(json.dumps({"source": SOURCE, "cases": cases}, indent=2))
