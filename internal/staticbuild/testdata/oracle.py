# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Run named pinned build methods on scratch local schema/path fixtures only."""
from __future__ import annotations

import ast
import hashlib
import json
from dataclasses import dataclass, field, replace
from pathlib import Path, PurePosixPath
import re
import shlex
import sys
import tempfile
from types import SimpleNamespace
import yaml

PIN = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
BASE = Path(sys.argv[1])


class ValidationError(Exception):
    def __init__(self, message, *, field, details=None):
        self.field = field


def tree(name, want):
    raw = (BASE / (name + ".py")).read_bytes()
    if hashlib.sha256(raw).hexdigest() != want:
        raise ValueError(f"expected pinned {name}.py from {PIN}")
    return ast.parse(raw)


def install(t, name, wanted, env):
    nodes = []
    for n in t.body:
        if isinstance(n, (ast.FunctionDef, ast.ClassDef)) and n.name in wanted:
            if n.name in ("resolve_build", "refuse_unsupported"):
                # Dependency injection from this fixed oracle, not Noust
                # service/registry import and no import from the source tree.
                n.body = [st for st in n.body if not isinstance(st, ast.ImportFrom)]
            nodes.append(n)
        if isinstance(n, ast.Assign) and any(isinstance(k, ast.Name) and k.id in wanted for k in n.targets):
            nodes.append(n)
        if isinstance(n, ast.AnnAssign) and isinstance(n.target, ast.Name) and n.target.id in wanted:
            nodes.append(n)
    exec(compile(ast.Module(body=nodes, type_ignores=[]), name + ".py", "exec"), env)


def only_build(v, *unused):
    if v is not None:
        raise AssertionError("oracle's supported fixture has no other deployment actions")
    return ()


env = dict(__name__=__name__, ValidationError=ValidationError, re=re, shlex=shlex, Path=Path, PurePosixPath=PurePosixPath,
           dataclass=dataclass, field=field, replace=replace, yaml=yaml, HookSet=tuple,
           _hooks=only_build, _backup=only_build)
install(tree("versions", "2f6fdc24ec06b42c11e7b2a4a57bc23146b1e286443a7214fd93d3aa7919874b"),
        "versions", {"RuntimeRequest", "parse_runtime", "_PIN", "_LANGUAGE_ALIASES", "RUNTIME_LANGUAGES"}, env)
install(tree("build_config", "a3a74807e9dee0b39a4cb95c80014e3d041e10c5090df672dbbbfc24120398a3"), "build_config",
        {"BuildConfig", "BUILD_KEYS", "join_argv", "_NEEDS_QUOTES", "MIN_TIMEOUT", "MAX_TIMEOUT", "project_dir",
         "refuse_links", "resolve_build", "refuse_unsupported", "_why_not"}, env)
install(tree("project_file", "7bfcae3607d631dc0068ff0652bdd11a6bf6527ad7c9a6765c2e4c4f268a1f59"), "project_file",
        {"ProjectFile", "PROJECT_FILES", "MAX_PROJECT_FILE_BYTES", "load_project_file", "parse_build_document",
         "_load_yaml", "_project", "_mapping", "_unknown", "_argv", "_build", "_build_flag",
         "_build_timeout", "_build_command", "_build_directory",
         "_TOP_KEYS", "_APPLIED_KEYS", "DECLARATIVE_KEYS", "_BUILD_KEYS", "_PATH_SEGMENT", "_MAX_BUILD_PATH"}, env)
static = next(n for n in tree("static", "baed3d6a352eac808ed1b397f5d1466f10327ee02df56752509c20c498b85cfb").body
              if isinstance(n, ast.ClassDef) and n.name == "StaticDeployer")
static_env = dict(env)
install(static, "static", {"_detect_static_dir", "BUILD_KEYS", "RUNTIME_LANGUAGES"}, static_env)
env["app_build_store"] = SimpleNamespace(get_document=lambda domain, store: store.operator)


def cases():
    yield dict(name="no-config")
    yield dict(name="empty-repository", repo="build: {}\n")
    yield dict(name="null-repository", repo="build: null\n", dotted=True)
    yield dict(name="operator-empty-replaces-entirely", repo="build: {base_directory: nested, build: compiler}\n", operator="")
    yield dict(name="operator-ignores-invalid-dual-names", repo="build: [bad\n", dual=True,
               operator="build: {cache: false}\n")
    yield dict(name="refuse-dual-repo-names", repo="build: {}\n", dual=True)
    yield dict(name="whole-operator", repo="build: {base_directory: nested, build: compiler, cache: true}\n",
               operator="build: {timeout: 60}\n")
    yield dict(name="operator-directives-unsupported", operator="hooks: {}\nbuild: {}\n")
    yield dict(name="detached-argv", repo="""build:
  install: [builder, '', 'two words', '$literal']
  build: >-
    compiler 'two words' "quote\\"inside" literal\\ word '#literal'
  runtime: ' NODEJS @ LTS '
  cache: off
  timeout: 86400
""", select=False)
    yield dict(name="joined-argv-apostrophe", repo="""build:
  build: ["render", "word's", "\\path", '']
""", select=False)
    yield dict(name="publish-normalized", repo="build: {base_directory: './apps//web/', publish_directory: './assets/output/'}\n",
               dirs=["apps/web"], indexes=["apps/web/public", "apps/web/assets/output"])
    yield dict(name="root-alias", repo="build: {base_directory: './', publish_directory: ' . '}\n",
               indexes=["public", "dist", "build", "www", "html", "."])
    yield dict(name="dist-over-root", repo="build: {}\n", indexes=["dist", "."])
    yield dict(name="default-www", indexes=["html", "www"])
    yield dict(name="base-first", repo="build: {base_directory: apps/web}\n", indexes=["public", "apps/web/dist"])
    yield dict(name="explicit-not-overrideable", repo="build: {publish_directory: dist}\n", dirs=["dist"], indexes=["public"])
    yield dict(name="no-index", indexes=[])
    yield dict(name="choose-build-directory", indexes=["build", "www"])
    yield dict(name="choose-html-directory", indexes=["html", "."])
    yield dict(name="missing-base", repo="build: {base_directory: apps/web}\n", indexes=["public"])
    yield dict(name="base-link", repo="build: {base_directory: loop/web}\n", symlink="loop", indexes=["."])
    yield dict(name="publish-link", repo="build: {publish_directory: loop}\n", symlink="loop")
    bad_values = [
        ("unknown-key", "build: {unknown: 1}"),
        ("wrong-map", "build: [nope]"),
        ("base-climb", "build: {base_directory: app/../private}"),
        ("base-abs", "build: {base_directory: /tmp}"),
        ("base-space", "build: {base_directory: 'a b'}"),
        ("base-backslash", r"build: {base_directory: 'a\b'}"),
        ("base-not-string", "build: {base_directory: 42}"),
        ("override-tilde", "build: {publish_directory: '~/x'}"),
        ("static-start", "build: {start: 'script --flag', publish_directory: dist}"),
        ("wrong-runtime-for-static", "build: {runtime: php@8.3}"),
        ("invalid-runtime", "build: {runtime: node@>=18}"),
        ("empty-program", "build: {build: ['', 'arg']}"),
        ("unterminated-quote", """build: {build: "render 'incomplete"}"""),
        ("climb-program", "build: {build: 'bin/../render'}"),
        ("argv-nonstring", "build: {build: [render, 12]}"),
        ("yaml-unclosed", "build: ["),
        ("cache-quoted", "build: {cache: 'off'}"),
        ("cache-number", "build: {cache: 1}"),
        ("timeout-bool", "build: {timeout: true}"),
        ("timeout-too-low", "build: {timeout: 59}"),
        ("timeout-too-high", "build: {timeout: 86401}"),
        ("timeout-too-fractional", "build: {timeout: 60.0}"),
    ]
    for name, code in bad_values:
        yield dict(name=name, operator=code + "\n", select=False)
    yield dict(name="python-pin", operator="build: {runtime: 'Python @ 3.12.1', timeout: 60, cache: YES}\n", select=False)
    yield dict(name="escape-double", operator=r'''build:
  build: 'render "a\$b" "a\\b" "b\"c" \| #literal'
''', select=False)


def run(c, parent):
    root = Path(parent) / "source"
    root.mkdir()
    if c.get("repo") is not None:
        (root / (".noust.yaml" if c.get("dotted") else "noust.yaml")).write_text(c["repo"], encoding="utf-8")
    if c.get("dual"):
        (root / ".noust.yaml").write_text("build: {}\n", encoding="utf-8")
    for d in c.get("dirs", ()):
        (root / d).mkdir(parents=True, exist_ok=True)
    for d in c.get("indexes", (".",)):
        (root / d).mkdir(parents=True, exist_ok=True)
        (root / d / "index.html").write_text("synthetic index", encoding="utf-8")
    if c.get("symlink"):
        other = Path(parent) / "other"
        (other / "web").mkdir(parents=True)
        (root / c["symlink"]).symlink_to(other)
    expected = {}
    try:
        cfg = env["resolve_build"](SimpleNamespace(domain="fixture.test"), root, SimpleNamespace(operator=c.get("operator")))
    except ValidationError as e:
        return dict(c, error=e.field)
    expected.update(config=cfg.to_dict(), declared=cfg.declared_keys,
                    install=cfg.install, build=cfg.build, start=cfg.start)
    try:
        env["refuse_unsupported"](cfg, "static", static_env["BUILD_KEYS"], static_env["RUNTIME_LANGUAGES"])
        if c.get("select", True):
            proj = env["project_dir"](root, cfg.base_directory)
            instance = SimpleNamespace(build_config=lambda: cfg, build_path=proj, static_dir=None,
                                       logger=SimpleNamespace(debug=lambda _text: None))
            static_env["_detect_static_dir"](instance)
            if (instance.static_dir / "index.html").exists():
                expected["output"] = str(instance.static_dir.relative_to(root))
            else:
                expected["output"] = "no-index"
    except ValidationError as e:
        expected["static_error"] = e.field
    return dict(c, **expected)


if not (sys.flags.isolated and sys.dont_write_bytecode):
    raise SystemExit("use python3 -IB")
results=[]
for case in cases():
    with tempfile.TemporaryDirectory(prefix="noust-build-oracle-", dir="/tmp") as p:
        results.append(run(case, p))
print(json.dumps(results, indent=2, ensure_ascii=False))
