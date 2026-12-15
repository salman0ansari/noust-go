# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Test only: run pinned 4.3.0 manifest parsing and planning on inert data."""

import hashlib
import json
import os
import sys
from pathlib import Path

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
if len(sys.argv) != 2 or not __debug__ or not sys.flags.isolated or not sys.dont_write_bytecode:
    raise SystemExit("Run python -IB internal/manifest/testdata/static_oracle.py src")
SRC = Path(sys.argv[1]).resolve(strict=True)


def offline(event, args):
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.spawn", "os.fork", "os.system")):
        raise RuntimeError("unexpected external operation")
    if event == "open" and args[2] & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND):
        raise RuntimeError("unexpected file write")


sys.addaudithook(offline)
for name, digest in {
    "manifest/schema.py": "a21a6ec79fdce9a2091f3b29d5dc2e83de15ca8a1ec8d28f32c5ec72cc572924",
    "manifest/plan.py": "26d15e1d17b57b0e5902a563e7bb8fbb8d2baa2f4593fed59a3990c677b5766d",
    "validators/domain.py": "e665c762efce6003d83cbfa8d41682aab570d435bd6d99ecd819d523a2bb7500",
}.items():
    assert hashlib.sha256((SRC / "noust" / name).read_bytes()).hexdigest() == digest
sys.path.insert(0, str(SRC))
import yaml
from noust.manifest.plan import RefusingResolver, plan
from noust.manifest.schema import parse

for name in ("manifest.plan", "manifest.schema", "validators.domain"):
    assert Path(sys.modules["noust." + name].__file__).resolve() == (
        SRC / "noust" / (name.replace(".", "/") + ".py")
    )

TEAMS = {"default": True, "east": True}
PROJECTS = {
    "default/default": ["production"],
    "default/shop": ["production"],
    "east/shop": ["production", "staging"],
}


class Fixture:
    """No client: accept precisely the three inventory reads in the pinned planner."""

    def __init__(self, rows):
        self.answers = {
            "/apps": {"apps": [dict(row, app_type="static") for row in rows]},
            "/teams": {"teams": [{"slug": t} for t in TEAMS]},
            "/projects": {"projects": [
                {"team": key.split("/")[0], "slug": key.split("/")[1], "environments": envs}
                for key, envs in PROJECTS.items()
            ]},
        }

    def get(self, path):
        return self.answers.pop(path)


def app(domain="shop.example.test", team="east", project="shop", environment="production"):
    return dict(domain=domain, team=team, project=project, environment=environment)


def example(name, declared, recorded):
    document = {"version": 1, "applications": [dict(a, type="static") for a in declared]}
    text = yaml.safe_dump(document, sort_keys=False)
    expected = []
    for encoded in (json.dumps(document), text):
        manifest = parse(encoded)
        assert not manifest.secrets()
        assert all(a.app_type == "static" and not a.source and not a.recipe and a.ssl
                   for a in manifest.applications)
        fixture = Fixture(recorded)
        expected.append(plan(manifest, fixture, RefusingResolver(), compare_env=False).to_dict())
        assert not fixture.answers and "app.create" not in expected[-1]["counts"]
    assert expected[0] == expected[1]
    return dict(name=name, document=document, yaml=text, recorded=recorded, plan=expected[0])


shop = app()
legacy = app(team="default")
other = app("other.test", "default", "default")
cases = [
    example("missing", [shop], []),
    example("registered", [app(" SHOP.Example.Test ", " EAST ", "Shop", "PRODUCTION")],
            [shop, other]),
    example("wrong-team", [shop], [legacy]),
    example("wrong-project", [legacy], [app(team="default", project="default")]),
    example("wrong-environment", [shop], [app(environment="staging")]),
    example("unknown-team", [app(team="west")], []),
    example("new-owners", [app(project="books", environment="review"),
                           app("extra.test", project="books", environment="review")], []),
    example("mixed", [shop, app("docs.test"), app("root.test", environment="qa"),
                      app("archive.test", project="books")],
            [other, legacy, app("docs.test"), app("root.test")]),
]
print(json.dumps(dict(source=SOURCE, teams=TEAMS, projects=PROJECTS, cases=cases), indent=2))
