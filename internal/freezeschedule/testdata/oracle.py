# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Pinned, offline reference for the Go freeze schedule tests, not a runtime dependency.

Pipe the pinned src/noust/core/deploy_freeze.py into python3 -ISB oracle.py.
Read only audited definitions. No Noust imports, database, system clock or application lookup.
"""

from __future__ import annotations

import ast
import hashlib
import json
import sys
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from types import SimpleNamespace

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
SHA256 = "ca5963eed77ba12f612bc4fbb73d4557536c6fb1cb70398231a1acd580773000"


def reference(source):
    if hashlib.sha256(source).hexdigest() != SHA256:
        raise SystemExit(f"expected src/noust/core/deploy_freeze.py from {SOURCE}")
    tree = ast.parse(source)
    definitions = []
    for node in tree.body:
        if isinstance(node, ast.ClassDef) and node.name == "Freeze":
            node.body = [
                part
                for part in node.body
                if isinstance(part, ast.AnnAssign)
                or (isinstance(part, ast.FunctionDef) and part.name == "state")
            ]
            definitions.append(node)
        elif isinstance(node, ast.FunctionDef) and node.name in {
            "_parse", "_from_row", "list_freezes", "active_for"
        }:
            definitions.append(node)
        elif isinstance(node, ast.Assign) and node.targets[0].id == "_SELECT":
            definitions.append(node)
    tree.body = definitions
    namespace = {
        "__name__": __name__,
        "__builtins__": {"__build_class__": __build_class__, "int": int, "str": str, "max": max},
        "dataclass": dataclass,
        "datetime": datetime,
        "timezone": timezone,
    }
    exec(compile(tree, "deploy_freeze.py", "exec"), namespace)
    return SimpleNamespace(**namespace)


class Snapshot:
    """Supply joined rows in the order requested by the one supported SELECT."""

    def __init__(self, rows, select):
        self.rows = rows
        self.select = select

    @contextmanager
    def _transaction(self):
        yield self

    def execute(self, sql):
        if sql != self.select + " ORDER BY f.id DESC":
            raise ValueError("unexpected query")

    def fetchall(self):
        return sorted(self.rows, key=lambda row: row[0], reverse=True)


APP = "a.example"
OTHER = "b.example"
START = "2026-12-15T11:00:00+00:00"
NOW = "2026-12-15T12:00:00+00:00"
END = "2026-12-15T13:00:00+00:00"
LATER = "2026-12-15T14:00:00+00:00"
MAXIMUM = "9999-12-31T23:59:59.999999+00:00"


def row(identifier, domain=None, *, start=START, end=None, lifted=None):
    return {
        "id": identifier,
        "domain": domain,
        "starts_at": start,
        "ends_at": end,
        "lifted_at": lifted,
    }


def cases():
    window = [row(3, APP, start=NOW, end=END)]
    yield "empty", NOW, []
    yield "one-microsecond-before-start", "2026-12-15T11:59:59.999999+00:00", window
    yield "start-inclusive", NOW, window
    yield "one-microsecond-before-end", "2026-12-15T12:59:59.999999+00:00", window
    yield "end-exclusive", END, window
    yield "indefinite-server", LATER, [row(11)]
    yield "finite-server-outlasts-app", NOW, [row(9, APP, end=END), row(2, end=LATER)]
    yield "finite-app-outlasts-server", NOW, [row(1, APP, end=LATER), row(8, end=END)]
    yield "server-no-end-outlasts-app", NOW, [row(12, APP, end=END), row(3)]
    yield "finite-tie-prefers-app", NOW, [row(80, end=END), row(1, APP, end=END)]
    yield "indefinite-tie-prefers-app", NOW, [row(2, APP), row(9)]
    yield "server-tie-prefers-highest-id", NOW, [row(2), row(11), row(3)]
    yield "app-tie-prefers-highest-id", NOW, [
        row(5, APP, end=END), row(23, end=END), row(4, APP, end=END)
    ]
    yield "other-app-is-still-visible", NOW, [row(11, OTHER)]
    yield "scope-is-exact", NOW, [row(12, APP.upper()), row(2, end=END)]
    yield "lifted-before-scheduled", NOW, [row(4, APP, start=END, lifted=START)]
    yield "lifted-before-ended", END, [row(3, end=NOW, lifted=START)]
    yield "future-lift-still-wins", NOW, [row(8, APP, lifted=END), row(3, end=LATER)]
    yield "mixed-history", NOW, [
        row(12, APP, start=LATER),
        row(1, APP, end=NOW),
        row(5, OTHER),
        row(10, APP, lifted=NOW),
        row(4, end=END),
        row(6, APP, end=END),
    ]
    yield "clock-and-start-same-instant", "2026-12-15T04:00:00-08:00", [
        row(1, APP, start="2026-12-15T17:30:00+05:30", end=END)
    ]
    yield "equivalent-end-offsets", NOW, [
        row(60, end=END), row(2, APP, end="2026-12-15T05:00:00-08:00")
    ]
    yield "end-order-is-not-lexical", NOW, [
        row(5, APP, end="2026-12-15T18:30:00+05:30"),
        row(1, end="2026-12-15T06:00:00-08:00"),
    ]
    yield "subsecond-end-difference", NOW, [
        row(30, APP, end=END), row(2, end="2026-12-15T13:00:00.000001+00:00")
    ]
    # Creation validates before the store truncates to seconds; zero-width rows can exist.
    yield "equal-bounds-before", START, [row(18, APP, start=NOW, end=NOW)]
    yield "equal-bounds-at", NOW, [row(18, APP, start=NOW, end=NOW)]
    # active_for uses datetime.max as a sort key, not a distinct infinity above it.
    near_max = "9999-12-31T23:59:59+00:00"
    yield "max-finite-ties-indefinite", near_max, [
        row(8, start=near_max), row(2, APP, start=near_max, end=MAXIMUM)
    ]
    yield "max-end-exclusive-indefinite-remains", MAXIMUM, [
        row(8, start=near_max), row(2, APP, start=near_max, end=MAXIMUM)
    ]


def evaluate(ref, name, now, rows):
    moment = datetime.fromisoformat(now)
    records = [
        (
            r["id"], r["domain"], "fixture", r["starts_at"], r["ends_at"], None,
            START, r["lifted_at"], None,
        )
        for r in rows
    ]
    store = Snapshot(records, ref._SELECT)
    visible = ref.list_freezes(store=store, now=moment)
    history = ref.list_freezes(include_past=True, store=store, now=moment)
    active = ref.active_for(APP, store=store, now=moment)
    return {
        "name": name,
        "now": now,
        "domain": APP,
        "rows": rows,
        "states": [ref._from_row(r).state(moment) for r in records],
        "visible_ids": [f.id for f in visible],
        "all_ids": [f.id for f in history],
        "active_id": active.id if active else None,
    }


if __name__ == "__main__":
    if not (sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode):
        raise SystemExit("use python3 -ISB oracle.py < deploy_freeze.py")
    ref = reference(sys.stdin.buffer.read())
    print(json.dumps([evaluate(ref, *case) for case in cases()], indent=2))
