# SPDX-License-Identifier: AGPL-3.0-or-later
"""Regenerate the detached guard goldens with Python 3.11+.

Export src/noust/core/{deploy_guard,deploy_freeze,app_rollout_store}.py from
7dc982b8e1c8e5a472e2a0d538187e491637cc4e into DIR. Then run:
    python3 -ISB oracle.py DIR > cases.json

No project imports. Only the named read-only definitions from the pinned blobs
are compiled. Test rows already represent joined app domains; the synthetic
cursor never runs SQL. Decisions are not proof that an app exists or that the
caller may deploy. Message text and override handling are outside this fixture.
"""

from __future__ import annotations

import ast
import hashlib
import json
import sys
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace


def load(module, digest, names, **deps):
    source = (Path(sys.argv[1]) / (module + ".py")).read_bytes()
    if hashlib.sha256(source).hexdigest() != digest:
        raise SystemExit(f"unexpected pinned source: {module}.py")
    nodes = []
    for node in ast.parse(source).body:
        if isinstance(node, (ast.FunctionDef, ast.ClassDef)) and node.name in names:
            nodes.append(node)
        if isinstance(node, ast.Assign) and any(
            isinstance(t, ast.Name) and t.id in names for t in node.targets
        ):
            nodes.append(node)
    env = dict(__name__=__name__, dataclass=dataclass, datetime=datetime, timezone=timezone, **deps)
    exec(compile(ast.Module(nodes, type_ignores=[]), module + ".py", "exec"), env)
    return SimpleNamespace(**{name: env[name] for name in names})


freeze = load(
    "deploy_freeze",
    "ca5963eed77ba12f612bc4fbb73d4557536c6fb1cb70398231a1acd580773000",
    ("Freeze", "_parse", "_from_row", "_SELECT", "list_freezes", "active_for"),
)
rollout = load(
    "app_rollout_store",
    "5f8da7542f1b3b5e4d4200fca61b826c50d7685e9b602dcedab2e0e197e7c4a7",
    ("Rollout", "get"),
)
guard = load(
    "deploy_guard",
    "cb1e29c0bb38503f7ea1d05826e432977be7422ae7f590d7a3f93b51912b969d",
    ("Gate", "_scope", "_until", "gate_for"),
    deploy_freeze=freeze,
    app_rollout_store=rollout,
)

APP = "shop.test"
OTHER = "other.test"
START = "2026-12-15T06:00:00Z"
NOW = "2026-12-15T07:00:00Z"
END = "2026-12-15T08:00:00Z"
LATER = "2026-12-15T09:00:00Z"


class Store:
    def __init__(self, case, missing):
        self.c = case
        self.missing = missing
        self.reads = []

    def get_app(self, domain):
        assert domain == self.c["domain"]
        self.reads.append("app")
        if self.missing:
            return None
        return SimpleNamespace(preview_parent="parent.test" if self.c["preview"] else None)

    @contextmanager
    def _transaction(self):
        yield self

    def execute(self, sql, params=()):
        if sql == freeze._SELECT + " ORDER BY f.id DESC" and not params:
            self.reads.append("freezes")
        elif sql.startswith("SELECT r.history_keep,") and params == (self.c["domain"],):
            self.reads.append("rollout")
        else:
            raise AssertionError("unexpected cursor request")

    def fetchall(self):
        assert self.reads[-1] == "freezes"
        return [
            (r["id"], r["domain"], "maintenance", r["starts_at"], r["ends_at"],
             "operator", START, r["lifted_at"], None)
            for r in sorted(self.c["rows"], key=lambda r: -r["id"])
        ]

    def fetchone(self):
        assert self.reads[-1] == "rollout"
        if self.missing or not self.c["paused"]:
            return None
        return (None, None, None, 1, START, self.c["paused_by"], "review in progress")


def row(id_, domain, start=START, end=END, lifted=None):
    return dict(id=id_, domain=domain, starts_at=start, ends_at=end, lifted_at=lifted)


def case(name, rows, *, automatic=True, preview=False, paused=True, actor="rollback",
         now=NOW, missing=False):
    c = dict(name=name, domain=APP, automatic=automatic, preview=preview,
             paused=paused, paused_by=actor if paused else None, now=now, rows=rows)
    store = Store(c, missing)
    result = guard.gate_for(APP, automatic=automatic, store=store, now=datetime.fromisoformat(now))
    selected = result.freeze if result else None
    # Assert short-circuit order, not just the final classification.
    reads = ["app"]
    if not preview:
        reads.append("freezes")
        if automatic and not selected:
            reads.append("rollout")
    assert store.reads == reads, (name, store.reads)
    return dict(c, kind=result.kind if result else "open",
                freeze_id=selected.id if selected else None,
                freeze_domain=selected.domain if selected else None,
                expected_paused_by=result.paused_by if result else None)


def examples():
    app = row(1, APP)
    server = row(4, None)
    other = row(9, OTHER, end=None)
    for mode in ("automatic", "manual"):
        automatic = mode == "automatic"
        for scope, rows in (("none", []), ("server", [server]), ("other", [other])):
            yield case(f"missing-app-{mode}-{scope}", rows, missing=True,
                       automatic=automatic, paused=False)
        for target in ("regular", "preview"):
            for status in ("paused", "unpaused"):
                for scope, rows in (("none", []), ("app", [app]), ("server", [server]),
                                    ("other", [other])):
                    yield case(f"{target}-{mode}-{status}-{scope}", rows, automatic=automatic,
                               preview=target == "preview", paused=status == "paused")
        for edge, now in (
            ("before-start", "2026-12-15T05:59:59.999999Z"),
            ("start", START),
            ("before-end", "2026-12-15T07:59:59.999999Z"),
            ("end", END),
            ("offset-at-end", "2026-12-15T13:30:00+05:30"),
        ):
            yield case(f"{mode}-{edge}", [app], automatic=automatic, now=now)

    yield case("pause-no-actor", [], actor=None)
    yield case("pause-empty-actor", [], actor="")
    yield case("pause-named-actor", [], actor="operator")
    yield case("lifted-app-falls-through", [row(1, APP, lifted=NOW)], actor="operator")
    yield case("future-lift-recorded", [row(1, None, lifted=LATER)])
    yield case("app-lifted-server-remains", [server, row(1, APP, end=None, lifted=NOW)])
    yield case("server-later", [app, other, row(2, None, end=LATER)])
    yield case("app-later", [row(1, APP, end=LATER), server])
    yield case("same-end-app-wins", [server, app])
    yield case("same-end-server-id", [row(11, None), server])
    yield case("same-end-app-id", [row(2, APP), server, app])
    yield case("open-ended-server", [app, row(3, None, end=None)])
    yield case("open-ended-both", [row(3, None, end=None), row(2, APP, end=None)])
    yield case("offset-app-ties", [row(1, APP, end="2026-12-15T13:30:00+05:30"), server])
    yield case("domain-case-exact", [row(6, "SHOP.test")])
    yield case("equal-stored-instants", [row(7, APP, start=NOW, end=NOW)])


if __name__ == "__main__":
    cases = list(examples())
    assert len(cases) == len({c["name"] for c in cases})
    print(json.dumps(cases, indent=2))
