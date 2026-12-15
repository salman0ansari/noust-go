# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Emit the pinned Python workspace subset oracle from a trusted source checkout."""

from __future__ import annotations

import ast
import builtins
import fnmatch
import hashlib
import io
import json
import os
import socket
import sys
from pathlib import Path, PurePosixPath
from types import SimpleNamespace

SOURCE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
FIXTURE_DIGEST = "5f3dee4b761ab008f7abb3861136769980ddf09565eedc244c0b019c4a9b0354"
SOURCES = {
    "deployers/workspaces.py": "15215e74903627da39bd1fd55680234e07c49eae9e744d887b5d9095e7dfb7ef",
    "core/source_rules.py": "3b5c768dbb32c701697a0d2d7d3b47accfe47bd309adbb79eda5eb45df7fd635",
    "deployers/registry.py": "6016c7220f4bfe20b3b526ac12ec7446cdfac9b05ed1509899f801488fc76a13",
    "deployers/nodejs.py": "41fc704daaaeff17f101af8768f8d72cb85627de42e5f8df90c626de2cdda170",
    "deployers/nextjs.py": "3f6888f25a634085d1ae542f40a32da5a376cd1b90e543f05db13dae9173ba1e",
    "deployers/helpers/package_manager.py": "ca00842242fab4f5b75419a6f0e6a3a2369f98cf7a18f2a29d9d36c9d852bd88",
}
ROOT = PurePosixPath("/fixture")
FILES: dict[PurePosixPath, str] = {}


def checked(data: bytes, digest: str) -> bytes:
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"source differs from pinned Noust {SOURCE}")
    return data


def audit(event, args):
    """Prevent writes and external side effects even on an unexpected code path."""
    if event == "open" and args[2] & (
        os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND
    ):
        raise ValueError("oracle refused a write")
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.spawn", "os.fork")) or event in {
        "os.system",
        "os.mkdir",
        "os.rmdir",
        "os.remove",
        "os.rename",
        "os.chmod",
        "os.chown",
        "os.link",
        "os.symlink",
        "os.truncate",
        "sqlite3.connect",
    }:
        raise ValueError("oracle refused an external operation")


class VirtualPath:
    """Read-only path layer holding just the synthetic workspace manifests."""

    def __init__(self, value):
        self.path = value

    def __truediv__(self, value):
        return VirtualPath(self.path / value)

    def __str__(self):
        return self.path.as_posix()

    @property
    def name(self):
        return self.path.name

    def relative_to(self, other):
        return self.path.relative_to(other.path)

    def exists(self):
        return self.is_file() or self.is_dir()

    def is_file(self):
        return self.path in FILES

    def is_dir(self):
        return any(self.path in path.parents for path in FILES)

    def is_symlink(self):
        return False

    def stat(self):
        return SimpleNamespace(st_size=len(self.read_bytes()))

    def read_text(self, **_kw):
        if self.path not in FILES:
            raise FileNotFoundError(self.name)
        return FILES[self.path]

    def read_bytes(self):
        return self.read_text().encode()

    def iterdir(self):
        children = {
            next(node for node in (path, *path.parents) if node.parent == self.path)
            for path in FILES
            if self.path in path.parents
        }
        return [VirtualPath(path) for path in sorted(children)]

    def glob(self, pattern):
        return [node for node in self.iterdir() if fnmatch.fnmatchcase(node.name, pattern)]

    def rglob(self, pattern):
        return [
            VirtualPath(path)
            for path in sorted(FILES)
            if self.path in path.parents and fnmatch.fnmatchcase(path.name, pattern)
        ]


def fixture(raw):
    """Use the exact upstream fixture function without importing or running pytest."""
    tree = ast.parse(raw)
    tree.body = [
        node
        for node in tree.body
        if isinstance(node, ast.Assign)
        or (isinstance(node, ast.FunctionDef) and node.name == "turbo")
    ]
    tree.body[-1].decorator_list = []
    namespace = {
        "Path": PurePosixPath,
        "write": lambda root, p, s="": FILES.update({root / p: s}),
        "write_json": lambda root, p, data: FILES.update({root / p: json.dumps(data)}),
    }
    exec(compile(tree, "tests/support/workspaces.py", "exec"), namespace)  # noqa: S102
    namespace["turbo"](ROOT)


def open_virtual(path, *args, **kwargs):
    if isinstance(path, VirtualPath):
        if args or kwargs:
            raise ValueError("unexpected virtual open flags")
        return io.StringIO(path.read_text())
    raise ValueError("the detector attempted to open a non-fixture file")


def bare_detect(cls, path):
    """Use real detector bodies, not constructors (which can open Noust's state)."""
    for choice in cls.in_detection_order():
        if choice.APP_TYPE != "auto":
            instance = object.__new__(choice)
            instance.logger = SimpleNamespace(debug=lambda *args: None)
            if instance.detect(path):
                return choice.APP_TYPE
    return None


def summarize(w, sr, label, changes):
    original_open = builtins.open
    builtins.open = open_virtual
    try:
        report = w.detect_workspaces(VirtualPath(ROOT))
    finally:
        builtins.open = original_open
    if report.problems:
        raise ValueError("unexpected problems in synthetic fixture")
    rows = []
    packages = []
    for item in report.workspaces:
        row = item.to_dict()
        del row["build"]
        row["matched_paths"] = [
            path
            for path in changes
            if item.deployable and sr.watch_paths_trigger(item.watch_paths, [path])
        ]
        row["affected"] = item.deployable and sr.watch_paths_trigger(item.watch_paths, changes)
        rows.append(row)
        package = json.loads(FILES[ROOT / item.directory / "package.json"])
        packages.append(
            {
                "name": item.name,
                "directory": item.directory,
                "dependencies": sorted(w._dependencies(package)),
                "primaryDependencies": sorted(
                    package.get("dependencies", {}) | package.get("devDependencies", {})
                ),
                "runtimeDependencies": sorted(package.get("dependencies", {})),
                "hasMain": "main" in package,
                "hasStart": "start" in package.get("scripts", {}),
                "hasNextConfig": any(
                    ROOT / item.directory / f"next.config.{ext}" in FILES
                    for ext in ("js", "mjs", "ts")
                ),
            }
        )
    return {
        "name": label,
        "input": {
            "tool": report.tool,
            "packageManager": report.package_manager,
            "rootFiles": [path for path in w.ROOT_FILES if ROOT / path in FILES],
            "packages": packages,
        },
        "changed": changes,
        "report": {
            "tool": report.tool,
            "package_manager": report.package_manager,
            "workspaces": rows,
        },
    }


def profiles(w, sr):
    for label, paths in (
        ("transitive-db", ["packages/db/schema.ts"]),
        ("transitive-config", ["packages/config/index.ts"]),
        ("web-only", ["apps/web/page.tsx"]),
        ("shared-ui", ["packages/ui/button.tsx"]),
        ("shared-lock", ["pnpm-lock.yaml"]),
        ("docs-only", ["README.md"]),
        ("mixed-order", ["README.md", "apps/web/page.tsx", "packages/ui/x.ts", "apps/api/main.ts"]),
        ("prefix-sibling", ["apps/web-shared/index.ts", "packages/uix/index.ts"]),
        ("directory-itself", ["apps/web", "apps/api"]),
        ("nested-files", ["apps/api/lib/new/deep/file.ts", "packages/ui/a/b/c/d/e.ts"]),
    ):
        yield summarize(w, sr, label, paths)

    FILES.pop(ROOT / "turbo.json")
    FILES[ROOT / "packages/config/package.json"] = json.dumps(
        {
            "name": "@acme/config",
            "main": "index.js",
            "optionalDependencies": {"@acme/db": "workspace:*"},
        }
    )
    FILES[ROOT / "apps/api/package.json"] = json.dumps(
        {
            "name": "@acme/api",
            "dependencies": {"express": "4", "@acme/api": "workspace:*"},
            "peerDependencies": {"@acme/db": "workspace:*"},
        }
    )
    yield summarize(w, sr, "pnpm-with-cycle-and-self", ["packages/config/x.js", "turbo.json"])

    FILES[ROOT / "pnpm-workspace.yaml"] = "packages:\n - apps/*\n - packages/*\n - tools\n"
    FILES[ROOT / "tools/package.json"] = json.dumps({"name": "tools"})
    FILES[ROOT / "apps/web/package.json"] = json.dumps(
        {
            "name": "web",
            "devDependencies": {"@acme/ui": "workspace:*"},
        }
    )
    FILES[ROOT / "apps/web/next.config.mjs"] = ""
    FILES[ROOT / ".npmrc"] = ""  # Presence only.
    yield summarize(w, sr, "pnpm-order-next-marker", [".npmrc", "tools/stuff"])


def main():
    if len(sys.argv) != 2 or not sys.flags.isolated or not sys.dont_write_bytecode:
        raise SystemExit("Usage: python3 -IB impact_oracle.py PINNED_SRC < PINNED_FIXTURE")
    src = Path(sys.argv[1]).resolve(strict=True)
    for relpath, digest in SOURCES.items():
        checked((src / "noust" / relpath).read_bytes(), digest)
    raw = checked(sys.stdin.buffer.read(8192), FIXTURE_DIGEST)
    # The upstream audit module reads a hostname at import. Keep it fictional.
    socket.gethostname = lambda: "noust-fixture.invalid"
    sys.addaudithook(audit)
    sys.path.insert(0, str(src))
    from noust.core import source_rules as sr
    from noust.deployers import workspaces as w
    from noust.deployers.registry import DeployerRegistry, _import_deployers

    fixture(raw)
    _import_deployers()
    DeployerRegistry.detect = classmethod(bare_detect)
    reports = list(profiles(w, sr))
    sys.stdout.write(
        "[\n" + ",\n".join(json.dumps(row, separators=(",", ":")) for row in reports) + "\n]\n"
    )


if __name__ == "__main__":
    main()
