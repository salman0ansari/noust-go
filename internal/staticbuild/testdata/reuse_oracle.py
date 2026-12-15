# SPDX-License-Identifier: AGPL-3.0-or-later
"""Detached Python Noust-dependency decisions; no binaries are invoked."""
from __future__ import annotations

import ast
import hashlib
import json
import os
import shlex
import sys
import tempfile
from dataclasses import dataclass, replace
from pathlib import Path
from types import SimpleNamespace

PINS = {
    "release_build": "2ff4a4d0d0d73e5e3e1f5b3c7fb173d59d12886d39ca7bc8eba614da9f72803c",
    "tree_names": "868af87c248ad6db8a294dc1360e6bc84e5e4a40f02cdd0dc23ad80b2e8cb724",
    "package_manager": "ca00842242fab4f5b75419a6f0e6a3a2369f98cf7a18f2a29d9d36c9d852bd88",
    "build": "cc4f10f4ea3007b572da011eb2f58c0b8d1607f9d60f47343fd4149c71695b8a",
    "release": "8ceeb9dc34f79bf4a043cf6484d86cda90748aadd62cbbdb5bb60a5fd8139f7a",
    "legacy_names": "3c3caf7d775445eb9c14fc0fab5c353538ed778344f40f4c1bd1e473b168183f",
}


def load(root: Path):
    parsed = {}
    for name, digest in PINS.items():
        src = (root / (name + ".py")).read_bytes()
        assert hashlib.sha256(src).hexdigest() == digest, name
        parsed[name] = ast.parse(src)

    def find(module, name):
        return next(
            n for n in ast.walk(parsed[module])
            if isinstance(n, (ast.ClassDef, ast.FunctionDef)) and n.name == name
        )

    def assigned(nodes, name):
        return next(
            n for n in nodes
            if isinstance(n, ast.Assign) and any(
                isinstance(k, ast.Name) and k.id == name for k in n.targets
            ) or isinstance(n, ast.AnnAssign) and isinstance(n.target, ast.Name) and n.target.id == name
        )

    def run(nodes, ns):
        f = ast.parse("from __future__ import annotations").body
        m = ast.fix_missing_locations(ast.Module(body=f + nodes, type_ignores=[]))
        exec(compile(m, "<pinned Noust AST>", "exec"), ns)

    ps = find("package_manager", "PackageManagerHelper")
    ps.body = [assigned(ps.body, "LOCK_FILES"), find("package_manager", "detect"),
               find("package_manager", "declared_manager")]
    pm = dict(json=json)
    run([assigned(parsed["package_manager"].body, "SUPPORTED_PACKAGE_MANAGERS"), ps], pm)

    trees = dict(legacy_names=SimpleNamespace(TREE_ENV_DIR="test-env", TREE_PHP_SETTINGS="test-php",
                                             TREE_PHP_TMP="test-php-tmp"))
    legacy = {}
    run([assigned(parsed["legacy_names"].body, "TREE_RUNTIME_STAMP")], legacy)
    trees["legacy_names"].TREE_RUNTIME_STAMP = legacy["TREE_RUNTIME_STAMP"]
    for name in ("ENV_DIR", "RUNTIME_STAMP", "PHP_SETTINGS", "PHP_TMP", "_LEGACY"):
        run([assigned(parsed["tree_names"].body, name)], trees)
    run([find("tree_names", x) for x in ("present", "adopt")], trees)

    ns = dict(os=os, json=json, replace=replace, shlex=shlex,
              tree_names=SimpleNamespace(**trees), PackageManagerHelper=pm["PackageManagerHelper"])
    for name in ("LOCKFILES", "DEPENDENCY_DIRS", "RUNTIME_STAMP_FILE", "VERSION_TIMEOUT", "COPY_TIMEOUT"):
        run([assigned(parsed["release_build"].body, name)], ns)
    run([find("release_build", x) for x in (
        "lockfiles_match", "_current_runtime_key", "_read_runtime_stamp",
        "_describe_runtime_change", "reuse_dependencies", "stamp_installed_dependencies",
    )], ns)
    run([find("build", "skip_build_cache"),
         find("release", "_install_release_dependencies")], ns)
    return ns


@dataclass(frozen=True)
class Active:
    path: Path
    id: str = "synthetic-review"


class Logger:
    def __getattr__(self, _):
        return lambda *_: None


class Filesystem:
    def write_text(self, p, data):
        p.write_text(data)

    def remove(self, p):
        p.unlink()

    def rename(self, a, b):
        a.rename(b)


class Runner:
    def __init__(self, facts):
        self.facts = facts
        self.copied = []

    def run(self, cmd, *, timeout, env=None):
        if len(cmd) == 2 and cmd[1] == "--version":
            assert timeout == 15 and env == {"SYNTHETIC": "versions owned by fixture"} and cmd[0] in {
                "node", "npm", "pnpm", "yarn", "bun", "python3",
            }
            return SimpleNamespace(success=cmd[0] in self.facts, output=self.facts.get(cmd[0], ""))
        assert timeout == 900 and cmd[:3] == ["cp", "-a", "--reflink=auto"] and len(cmd) == 5
        before, after = map(Path, cmd[3:])
        assert before.name == after.name and before.name in {"node_modules", ".venv", "venv"}
        assert ".noust-runtime.json" in {x.name for x in before.iterdir()} or (
            before / ".wasm-runtime.json"
        ).is_file()
        self.copied.append(after.name)
        # This is a recording fake: no actual cp, dependencies, or package
        # data. Both pinned adoption branches are read only for this oracle.
        return SimpleNamespace(success=True)


def materialize(root, entries):
    root.mkdir(mode=0o700)
    for name, value in sorted(entries.items()):
        p = root / name
        p.parent.mkdir(parents=True, exist_ok=True)
        if value == {"directory": True}:
            p.mkdir(exist_ok=True)
        elif isinstance(value, dict):
            p.symlink_to(value["link"])
        else:
            p.write_bytes(value.encode())


def outcome(ns, case):
    with tempfile.TemporaryDirectory(prefix="noust-dep-oracle-") as d:
        root = Path(d)
        materialize(root / "candidate", case["new"])
        active = None
        if case["old"] is not None:
            materialize(root / "active", case["old"])
            active = Active(root / "active")
        flow = []
        cfg = SimpleNamespace(base_directory=case["base"], install=case["install"], cache=case["cache"])
        self = SimpleNamespace(
            _require_staged=lambda: SimpleNamespace(manager=SimpleNamespace(current=lambda: active)),
            build_config=lambda: cfg,
            _runtime_environment=lambda **_: {"SYNTHETIC": "versions owned by fixture"},
            build_path=root / "candidate" / case["base"], fs=Filesystem(), logger=Logger(),
            runner=Runner(case["facts"]), no_cache=case["no_cache"],
            install_dependencies=lambda: flow.append("install"),
            pre_install=lambda: flow.append("pre"),
            post_install=lambda: flow.append("post"),
        )
        self.skip_build_cache = lambda: ns["skip_build_cache"](self)
        ns["_install_release_dependencies"](self)
        reused = self.dependencies_reused_from == "synthetic-review"
        assert flow == (["pre", "post"] if reused else ["install"])
        return dict(reused=reused, directories=self.runner.copied if reused else [],
                    partial_copies_before_fallback=self.runner.copied if not reused else [])


FACTS = {"node": "v22.7.0", "npm": "10.8.3", "pnpm": "9.9.1", "bun": "1.1.29",
         "yarn": "4.4.1", "python3": "Python 3.12.6"}
CUR = ".noust-runtime.json"
LEG = ".wasm-runtime.json"
NODE = "node_modules/"
PY = ".venv/"
NATIVE = {"node": FACTS["node"], "pnpm": FACTS["pnpm"]}
PYSTAMP = {"python3": FACTS["python3"]}


def row(name, new=None, old=None, **extras):
    r = dict(name=name,
             new=dict({"pnpm-lock.yaml": "fixture lock\n"} if new is None else new),
             old=dict({"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE)}
                      if old is None else old),
             facts=dict(FACTS), base="", no_cache=False, cache=None, install=[], go_refusal="")
    r.update(extras)
    return r


def cases(ns):
    rows = [
        row("default-incremental"), row("explicit-incremental", cache=True),
        row("explicit-clean", no_cache=True), row("configured-clean", cache=False),
        row("clean-over-configured-incremental", no_cache=True, cache=True),
        row("active-absent") | {"old": None},
        row("no-lock-either-side", new={}, old={NODE + CUR: json.dumps(NATIVE)}),
        row("dangling-lock-symlink", new={"pnpm-lock.yaml": {"link": "missing"}}),
        row("source-without-dependency-directory", old={"pnpm-lock.yaml": "fixture lock\n"}),
        row("source-dependency-is-a-file", old={"pnpm-lock.yaml": "fixture lock\n", "node_modules": "sample"}),
        row("source-dependency-is-link", old={"pnpm-lock.yaml": "fixture lock\n", "node_modules": {"link": "missing"}}),
        row("destination-directory-exists", new={"pnpm-lock.yaml": "fixture lock\n", "node_modules": {"directory": True}}),
        row("destination-file-exists", new={"pnpm-lock.yaml": "fixture lock\n", "node_modules": "occupied"}),
        row("destination-dangling-link-exists", new={"pnpm-lock.yaml": "fixture lock\n", "node_modules": {"link": "missing"}}),
        row("runtime-command-had-no-version", facts={"pnpm": "9.9.1"}),
        row("manager-command-had-no-version", facts={"node": "v22.7.0"}),
        row("node-version-drift", facts=FACTS | {"node": "v22.8.0"}),
        row("pnpm-version-drift", facts=FACTS | {"pnpm": "9.9.2"}),
        row("legacy-only", old={"pnpm-lock.yaml": "fixture lock\n", NODE + LEG: json.dumps(NATIVE)}),
        row("modern-wins", old={"pnpm-lock.yaml": "fixture lock\n", NODE + LEG: "false", NODE + CUR: json.dumps(NATIVE)}),
        row("current-link-is-not-read", old={"pnpm-lock.yaml": "fixture lock\n", NODE + LEG: json.dumps(NATIVE), NODE + CUR: {"link": "missing"}}),
        row("invalid-modern-does-not-use-valid-legacy", old={"pnpm-lock.yaml": "fixture lock\n", NODE + LEG: json.dumps(NATIVE), NODE + CUR: "false"}),
        row("non-file-modern-does-not-use-valid-legacy", old={"pnpm-lock.yaml": "fixture lock\n", NODE + LEG: json.dumps(NATIVE), NODE + CUR: {"directory": True}}),
        row("stamp-absent", old={"pnpm-lock.yaml": "fixture lock\n", "node_modules": {"directory": True}}),
        row("stamp-json-trailing-data", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE) + "null"}),
        row("stamp-json-non-string", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: '{"node":null,"pnpm":"9.9.1"}'}),
        row("stamp-empty-object", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: "{}"}),
        row("stamp-unexpected-component", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE | {"other": "1"})}),
        row("unchanged-extra-install-argv", install=["fixture", "a b", "it's", ""],
            old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE | {"install": shlex.join(["fixture", "a b", "it's", ""])})}),
        row("quoted-nonascii-and-metacharacters-in-stamp", install=["pnpm", "install", "café", "x?y[1]"],
            old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE | {"install": shlex.join(["pnpm", "install", "café", "x?y[1]"])})}),
        row("looser-display-quoting-is-not-a-stamp", install=["pnpm", "install", "café", "x?y[1]"],
            old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE | {"install": "pnpm install café x?y[1]"})}),
        row("changed-extra-install-argv", install=["fixture", "just a plan"]),
        row("old-extra-install-argv-must-not-survive", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE | {"install": "fixture-old"})}),
        row("both-node-and-venv", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE), PY + CUR: json.dumps(PYSTAMP)}),
        row("invalid-later-dir-falls-back", old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE), PY + CUR: "{}"}),
        row("venv-overlapping-target-skipped", new={"pnpm-lock.yaml": "fixture lock\n", NODE.rstrip("/"): {"link": "missing"}}, old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: json.dumps(NATIVE), "venv/" + LEG: json.dumps(PYSTAMP)}),
        row("scoped-base", base="apps/web", new={"pnpm-lock.yaml": "root drift", "apps/web/pnpm-lock.yaml": "inner lock"},
            old={"pnpm-lock.yaml": "outside base", "apps/web/pnpm-lock.yaml": "inner lock",
                 "apps/web/" + NODE + CUR: json.dumps(NATIVE)}),
        row("active-base-missing", base="apps/web", new={"apps/web/pnpm-lock.yaml": "inner lock"}),
    ]
    node_managers = {"pnpm-lock.yaml": "pnpm", "bun.lockb": "bun", "bun.lock": "bun",
                     "yarn.lock": "yarn", "package-lock.json": "npm"}
    for name in ns["LOCKFILES"]:
        if name in node_managers:
            pm = node_managers[name]
            directory, stamp = NODE, {"node": FACTS["node"], pm: FACTS[pm]}
        else:
            directory, stamp = PY, PYSTAMP
        old = {name: "opaque fixture bytes\n", directory + CUR: json.dumps(stamp)}
        rows += [
            row("matches-" + name, old=old, new={name: old[name]}),
            row("byte-change-" + name, old=old, new={name: old[name].rstrip()}),
            row("missing-" + name, old=old, new={}),
            row("added-" + name, old={directory + CUR: json.dumps(stamp)}, new={name: old[name]}),
        ]
    for name, decl in (("bun", "bun@1.1.29"), ("npm", "unknown-manager@1"),
                        ("yarn", "yarn"), ("npm", None)):
        new = {"requirements.txt": "sample one"}
        if decl:
            new["package.json"] = json.dumps({"packageManager": decl})
        rows.append(row("declared-manager-" + str(decl), new=new,
                        old={"requirements.txt": "sample one", NODE + CUR:
                             json.dumps({"node": FACTS["node"], name: FACTS[name]})}))
    for locks, manager in [(node_managers, "pnpm"), ({k: v for k, v in node_managers.items() if v != "pnpm"}, "bun"),
                            ({"yarn.lock": "yarn", "package-lock.json": "npm"}, "yarn")]:
        new = {k: "lock sample\n" for k in locks}
        rows.append(row("precedence-" + manager, new=new,
                        old=new | {NODE + CUR: json.dumps({"node": FACTS["node"], manager: FACTS[manager]})}))
    rows.append(row("shrinkwrap-only-not-a-reuse-lock", new={"npm-shrinkwrap.json": "same"},
                    old={"npm-shrinkwrap.json": "same", NODE + CUR: json.dumps({"node": FACTS["node"], "npm": FACTS["npm"]})}))
    rows.append(row("extra-shrinkwrap-manager", new={"requirements.txt": "same", "npm-shrinkwrap.json": "same"},
                    old={"requirements.txt": "same", "npm-shrinkwrap.json": "same",
                         NODE + CUR: json.dumps({"node": FACTS["node"], "npm": FACTS["npm"]})}))
    rows.append(row("strict-shrinkwrap-drift", new={"pnpm-lock.yaml": "fixture lock\n", "npm-shrinkwrap.json": "new"},
                    go_refusal="lockfiles_changed"))
    rows.append(row("strict-duplicate-stamp-field",
                    old={"pnpm-lock.yaml": "fixture lock\n", NODE + CUR: '{"node":"v0","node":"v22.7.0","pnpm":"9.9.1"}'},
                    go_refusal="runtime_stamp_unavailable"))
    rows.append(row("strict-directories-are-not-locks",
                    new={"pnpm-lock.yaml": "fixture lock\n", "package-lock.json": {"directory": True}},
                    old={"pnpm-lock.yaml": "fixture lock\n", "package-lock.json": {"directory": True}, NODE + CUR: json.dumps(NATIVE)},
                    go_refusal="unsafe_lock_metadata"))
    return rows


if __name__ == "__main__":
    ns = load(Path(sys.argv[1]))
    rows = cases(ns)
    for r in rows:
        r["python"] = outcome(ns, r)
    print(json.dumps(rows, sort_keys=True, separators=(",", ":")))
