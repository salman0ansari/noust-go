# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Only the pinned freeze core, with a fixed clock and an in-memory fixture.

Pipe src/noust/core/deploy_freeze.py from the recorded revision into this
program. No network, Noust imports, local configuration, or real database.
"""

from __future__ import annotations

import ast
import hashlib
import json
import sqlite3
import sys
from contextlib import contextmanager
from dataclasses import asdict, dataclass
from datetime import datetime, timedelta, timezone
from types import SimpleNamespace


REV = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
SHA = "ca5963eed77ba12f612bc4fbb73d4557536c6fb1cb70398231a1acd580773000"
APP = "app.example.test"
PEER = "peer.example.test"
APPS = [APP, PEER, "App.example.test"]  # exact, not lowercased
NOW = "2026-12-15T12:00:00.123456Z"
FUTURE = "2026-12-16T12:00:00Z"
ONE = "2026-12-15T13:00:00Z"
TWO = "2026-12-15T14:00:00Z"


class Refusal(Exception):
    def __init__(self, _text, *, field, details=None):
        self.field = field


class UnknownApp(Exception):
    def __init__(self, _text, *, details=None):
        pass


class InvalidReplacement(Exception):
    pass


def load_reference(source):
    if hashlib.sha256(source).hexdigest() != SHA:
        raise ValueError(f"expected pinned deploy_freeze.py at {REV}")
    tree = ast.parse(source)
    wanted = {
        "_parse", "_iso", "parse_moment", "_from_row", "create",
        "get_freeze", "list_freezes", "active_for", "lift", "Freeze",
    }
    constants = {"MAX_REASON", "MAX_DAYS", "SERVER", "_SELECT"}
    tree.body = [
        n for n in tree.body
        if (
            isinstance(n, (ast.FunctionDef, ast.ClassDef)) and n.name in wanted
            or isinstance(n, ast.Assign) and isinstance(n.targets[0], ast.Name)
            and n.targets[0].id in constants
        )
    ]
    events = []
    ns = {
        "__name__": __name__,
        "__builtins__": {
            "__build_class__": __build_class__, "bool": bool, "int": int,
            "isinstance": isinstance, "len": len, "max": max, "str": str,
            "ValueError": ValueError,
        },
        "dataclass": dataclass, "datetime": datetime, "timedelta": timedelta,
        "timezone": timezone, "audit": SimpleNamespace(record=lambda *a, **k: events.append((a, k))),
        "ValidationError": Refusal, "NoustError": UnknownApp,
    }
    exec(compile(tree, "deploy_freeze.py", "exec"), ns)
    return ns, events


class FixtureStore:
    def __init__(self):
        self.db = sqlite3.connect(":memory:")
        self.db.execute("PRAGMA foreign_keys=ON")
        self.db.executescript("""
        CREATE TABLE apps(id INTEGER PRIMARY KEY, domain TEXT UNIQUE NOT NULL);
        CREATE TABLE deploy_freezes(
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            app_id INTEGER REFERENCES apps(id) ON DELETE CASCADE,
            reason TEXT NOT NULL, starts_at TEXT NOT NULL, ends_at TEXT,
            created_by TEXT, created_at TEXT NOT NULL, lifted_at TEXT, lifted_by TEXT
        );
        """)
        self.db.executemany("INSERT INTO apps(domain) VALUES(?)", [(a,) for a in APPS])
        self.db.commit()

    @contextmanager
    def _transaction(self):
        with self.db:
            cursor = self.db.cursor()
            try:
                yield cursor
            finally:
                cursor.close()


def create(reason, **kw):
    return {"create": {"reason": reason, **kw}}


def lift(**kw):
    return {"lift": kw}


def replace(identifier, reason, **kw):
    return {"replace": {"id": identifier, "new": {"reason": reason, **kw}}}


def sequences():
    yield "scopes-and-history", [
        (NOW, create("  \u001cincident 412\x1f  ", by="first manager")),
        (NOW, create("app finite", domain=APP, ends_at=ONE)),
        (NOW, create("app scheduled", domain=APP, starts_at=FUTURE)),
        (NOW, create("app no end", domain=APP, by="another manager")),
        (NOW, create("app higher id", domain=APP)),
        (NOW, create("peer no end", domain=PEER)),
        (NOW, create("case-sensitive app", domain="App.example.test")),
        (NOW, lift(domain=APP, by="resolver")),
        (NOW, lift(domain=APP, by="noop")),
        (NOW, lift(id=1, domain=PEER)),
        (NOW, create("temporary server", ends_at=ONE)),
        (ONE, lift(id=8, by="too late")),
        (ONE, lift(domain=PEER, by="peer manager")),
        (ONE, lift(id=999)),
        (ONE, lift(id=-1)),
        (ONE, lift(domain="unknown.example.test")),
    ]
    yield "tie-breaks-and-offsets", [
        (NOW, create("server end", starts_at="2026-12-15T06:30:00+05:30", ends_at=ONE)),
        (NOW, create("app equal end", domain=APP, starts_at="2026-12-15T17:30:00+05:30",
                     ends_at="2026-12-15T05:00:00-08:00")),
        (NOW, create("app equal later id", domain=APP, ends_at=ONE)),
        (NOW, create("server latest end", ends_at=TWO)),
        (NOW, lift(id=4, by="lift last-ending server")),
        (ONE, create("exact end is inactive")),
        (ONE, lift()),
    ]
    yield "relative-time-and-reasons", [
        (NOW, create("half hour", hours=.5)),
        (NOW, create("from requested start", starts_at=FUTURE, hours=1.25)),
        (NOW, create("90 days is allowed", hours=2160)),
        (NOW, create("90 days plus ten microseconds", hours=2160.000000003)),
        (NOW, create("explicit maximum end", ends_at="2027-03-15T12:00:00.123456Z")),
        (NOW, create("explicit one microsecond too long", ends_at="2027-03-15T12:00:00.123457Z")),
        (NOW, create("one microsecond", hours=1 / 3600000000, starts_at="2026-12-15T12:00:00.999999Z")),
        (NOW, create("rounded to zero", hours=.5 / 3600000000)),
        (NOW, create("positive but equal stored bounds", hours=0.1 / 3600)),
        (NOW, create("🟢" * 300)),
        (NOW, create("🟢" * 301)),
        (NOW, create("\t\n\u2003\u001d")),
        (NOW, create('newest", plus commas, kept\ninside', by="")),
    ]
    yield "rejected-edits", [
        (NOW, create("", domain="missing.example.test", ends_at=ONE, hours=5)),
        (NOW, create("both ends", ends_at=ONE, hours=5)),
        (NOW, create("hours zero", hours=0)),
        (NOW, create("hours negative", hours=-1)),
        (NOW, create("end equals start", starts_at=ONE, ends_at=ONE)),
        (NOW, create("end before start", starts_at=TWO, ends_at=ONE)),
        (NOW, create("unknown app", domain="missing.example.test")),
        (NOW, create("empty app is not server", domain="")),
    ]
    yield "replace-by-composition", [
        (NOW, create("initial", domain=APP, starts_at=FUTURE, by="original")),
        (NOW, replace(1, "amended timing", domain=APP, ends_at=ONE, by="replacement")),
        (NOW, replace(2, "unexpected change of scope", ends_at=TWO)),
        (NOW, replace(2, "too long", domain=APP, hours=2200)),
        (NOW, replace(1, "already lifted", domain=APP)),
        (ONE, replace(2, "already ended", domain=APP)),
        (ONE, create("server initial", by="server")),
        (ONE, replace(3, "server replacement", by="server newer")),
    ]


def shape(f):
    obj = asdict(f)
    # Go's canonical UTC time spelling; the represented moments are identical.
    for key in ("starts_at", "ends_at", "created_at", "lifted_at"):
        if obj[key] is not None and obj[key].endswith("+00:00"):
            obj[key] = obj[key][:-6] + "Z"
    return obj


def make(ref, body, store):
    args = dict(body)
    args["until_hours"] = args.pop("hours", None)
    return ref["create"](**args, store=store)


def evaluate(ref, events, name, steps):
    store = FixtureStore()
    out = []
    for raw_clock, operation in steps:
        now = datetime.fromisoformat(raw_clock.replace("Z", "+00:00"))
        ref["utc_now"] = lambda: now
        before_audit = len(events)
        err, created, lifted = "", None, []
        try:
            if "create" in operation:
                created = make(ref, operation["create"], store)
            elif "lift" in operation:
                body = dict(operation["lift"])
                body["identifier"] = body.pop("id", None)
                lifted = ref["lift"](**body, store=store)
            else:
                r = operation["replace"]
                old = ref["get_freeze"](r["id"], store=store)
                if old is None or old.domain != r["new"].get("domain") or old.state(now) not in ("active", "scheduled"):
                    raise InvalidReplacement
                # Composition oracle only, not a Python API claiming atomic
                # replace. The Go fixture later applies the plan atomically.
                created = make(ref, r["new"], store)
                lifted = ref["lift"](identifier=r["id"], by=r["new"].get("by"), store=store)
        except Refusal as exc:
            err = exc.field
        except UnknownApp:
            err = "unknown-app"
        except InvalidReplacement:
            err = "replace"
        assert len(events) - before_audit == int(created is not None) + len(lifted)
        history = ref["list_freezes"](include_past=True, store=store, now=now)
        visible = ref["list_freezes"](store=store, now=now)
        active = ref["active_for"](APP, store=store, now=now)
        ascending = history[::-1]
        out.append({
            "now": raw_clock, "request": operation, "error": err,
            "created": shape(created) if created else None, "lifted": [shape(f) for f in lifted],
            "calendar": {"apps": APPS, "last_id": history[0].id if history else 0, "rows": [shape(f) for f in ascending]},
            "view": {"states": [f.state(now) for f in ascending], "visible_ids": [f.id for f in visible],
                     "all_ids": [f.id for f in history], "active_id": active.id if active else None},
        })
    store.db.close()
    return {"name": name, "steps": out}


if __name__ == "__main__":
    if not (sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode):
        raise SystemExit("use python3 -ISB manage_oracle.py < deploy_freeze.py")
    core, audit_events = load_reference(sys.stdin.buffer.read())
    print(json.dumps({"app": APP, "apps": APPS, "sequences": [
        evaluate(core, audit_events, *x) for x in sequences()
    ]}, indent=2))
