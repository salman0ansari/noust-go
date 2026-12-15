# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Offline, test-only reference: invoke the 4.3.0 handler without a server."""

import hashlib
import json
import os
import sqlite3
import sys
from pathlib import Path
from unittest.mock import patch

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("Use python -IB internal/panel/testdata/app_runs.py src")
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
    name = path.relative_to(src).as_posix()
    digest.update(name.encode() + b"\0" + hashlib.sha256(path.read_bytes()).digest())
assert digest.hexdigest() == "a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52"
sys.pycache_prefix = str(src / ".runs-unused-bytecode")
assert not Path(sys.pycache_prefix).exists()
sys.path.insert(0, str(src))
from fastapi import HTTPException

from noust.core import store
from noust.core.container_store import ContainerSettings, ContainerStore
from noust.core.exceptions import NoustError
from noust.core.teams import ownership
from noust.core.teams.scope import Scope, bind
# The audit module requests a hostname at import. Supply only a synthetic label.
patch("socket.gethostname", return_value="oracle.test").start()
from noust.deployers.helpers import container_settings
from noust.web.api.app_runs import get_app_runs
from noust.web.api.deps import status_for

assert Path(store.__file__).resolve() == src / "noust/core/store.py"
assert store.SCHEMA_VERSION == 18


class Memory(store.NoustStore):
    def __init__(self, db):
        self.db = db

    def _get_connection(self):
        return self.db


def response(domain):
    try:
        data = get_app_runs(domain, session={}).model_dump(mode="json")
    except HTTPException as exc:
        return {"status": exc.status_code}
    except NoustError as exc:
        return {"status": status_for(exc)}
    assert set(data) == {"domain", "form", "via", "image"}
    omitted = data["image"] is not None
    data["image"] = None
    return {"status": 200, "response": data, "image_withheld": omitted}


inputs = [
    ("native", "python", None),
    ("static", "static", None),
    ("stack", "docker-compose", None),
    ("legacy", "container", None),
    ("built", "container", "dockerfile"),
    ("pack", "container", "railpack"),
    ("registry", "container", "image"),
    ("adopted", "adopted", None),
    ("unknown", "unknown", None),
]
db = sqlite3.connect(":memory:")
try:
    db.row_factory = sqlite3.Row
    db.executescript("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY")
    fixture = Memory(db)
    assert fixture._create_fresh_schema()
    for label, kind, method in inputs:
        domain = label + ".example.test"
        with ownership.ownership_target(1, 1):
            app = fixture.create_app(store.App(domain=domain, app_type=kind, is_static=kind == "static"))
        if method:
            image = "registry.example.test/team/demo:v1" if method == "image" else None
            settings = ContainerSettings(method=method, image=image)
            assert ContainerStore(fixture).save(domain, settings, actor=None)
        if method == "railpack":
            fixture.record_release(store.ReleaseRecord(
                id="20260102-030405-nogit", app_id=app.id, status="active",
                created_at="2026-01-02T03:04:05+00:00",
            ))
    assert not db.in_transaction and not db.execute("PRAGMA foreign_key_check").fetchall()
    db.execute("PRAGMA query_only=ON")
    results = []
    with patch.object(store, "get_store", return_value=fixture), patch.object(
        container_settings, "get_store", return_value=fixture
    ):
        for label, kind, method in inputs:
            domain = label + ".example.test"
            result = response(domain)
            assert result["status"] == (400 if kind in ("adopted", "unknown") else 200)
            assert result.get("image_withheld", False) == (method in ("image", "railpack"))
            results.append(dict(domain=domain, app_type=kind, method=method, **result))
        assert response("NATIVE.EXAMPLE.TEST") == response("native.example.test")
        assert response("missing.example.test") == {"status": 404}
        assert response("native.example.test:80") == {"status": 400}
        with bind(Scope.nothing()):
            assert response("native.example.test") == {"status": 404}
finally:
    db.close()
print(json.dumps({"source": SOURCE, "cases": results}, indent=2))
