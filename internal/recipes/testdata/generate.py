# Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Offline test oracle: python3 -IB internal/recipes/testdata/generate.py src [--write]."""

from __future__ import annotations

import argparse
import ast
import hashlib
import json
import os
import re
import stat
import sys
from datetime import date
from pathlib import Path
from types import SimpleNamespace

import yaml

COMMIT = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
SOURCE_SHA256 = "cb3c0836fa4495b3cb80bcd2d10fd4042b0c68b235a4aefb597a13a1e3a74eb0"
EXTRAS = ("tested.json", "model.py", "catalog.py", "tested.py")
CLOSED = ("CATEGORIES", "KINDS", "UNAVAILABLE_CODES", "ROOT_EQUIVALENT_KINDS")
FUNCTIONS = {"catalog.py": ("list_recipes", "search_recipes"), "tested.py": ("tested_view",)}
PACKAGE = Path(__file__).resolve().parents[1]


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def bounded_read(path: Path, limit: int) -> bytes:
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as handle:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise ValueError(f"not a regular file: {path.name}")
        data = handle.read(limit + 1)
    if len(data) > limit:
        raise ValueError(f"oversized file: {path.name}")
    return data


def pinned(src: Path) -> dict[str, bytes]:
    """Hash the exact buffers that will be parsed, never importing the checkout."""
    directory = src / "noust" / "recipes"
    if directory.is_symlink() or directory.parent.is_symlink():
        raise ValueError("symlinked recipe directory")
    names = list(EXTRAS)
    for entry in directory.iterdir():
        if entry.name.endswith(".yaml"):
            if len(names) >= 440 + len(EXTRAS) or not re.fullmatch(
                r"[a-z0-9][a-z0-9-]{0,39}\.yaml", entry.name
            ):
                raise ValueError("unexpected recipe inventory")
            names.append(entry.name)
    if len(names) != 440 + len(EXTRAS):
        raise ValueError("expected 440 top-level recipes")
    files = {name: bounded_read(directory / name, 65536) for name in sorted(names)}
    inventory = "".join(f"{sha(data)}  {name}\n" for name, data in files.items())
    if sha(inventory.encode()) != SOURCE_SHA256:
        raise ValueError(f"inputs differ from pinned Noust {COMMIT}")
    return files


class Card(SimpleNamespace):
    """Minimal interface used by upstream search; no install fields."""

    def summary(self):
        return {"tested": self.tested}


def oracle(files, cards, runs):
    """Use only three reviewed functions, *after* checking the exact source bytes."""
    namespace = {
        "__builtins__": {"sorted": sorted, "all": all},
        "_load_all": lambda: (cards, []),
        "recipe_error_for_filter": lambda field, value, allowed: ValueError(field),
        "tested_recipes": lambda: runs,
    }
    for node in ast.parse(files["model.py"]).body:
        if isinstance(node, ast.Assign) and isinstance(node.targets[0], ast.Name):
            key = node.targets[0].id
            if key in CLOSED:
                namespace[key] = ast.literal_eval(node.value)
    for filename, wanted in FUNCTIONS.items():
        tree = ast.parse(files[filename])
        tree.body = [n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name in wanted]
        if tuple(n.name for n in tree.body) != wanted:
            raise ValueError("unexpected oracle functions")
        # No imports or top-level execution. Annotations are deferred as in upstream.
        exec(compile(tree, filename, "exec"), namespace)  # noqa: S102
    return SimpleNamespace(**namespace)


def project(name, data, ref):
    # Never render templates or pass YAML through to the result.
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    row = yaml.load(data, Loader=loader)  # noqa: S506 - the two upstream safe loaders
    if row["schema"] != 2 or row["name"] != name:
        raise ValueError(f"unexpected schema or name: {name}")
    fields = {
        key: row[key] for key in ("name", "title", "slogan", "description", "category", "tags")
    }
    card = Card(
        **fields,
        kind=row.get("kind", "native"),
        version=row.get("version") or None,
        available=row.get("available", True),
        unavailable_code=row.get("unavailable_code"),
        root_equivalent=row.get("root_equivalent"),
        tested=None,
        origin="shipped",
    )
    tested = ref.tested_view(card.name, card.version or "", card.origin)
    if tested is not None:
        card.tested = {field: tested[field] for field in ("version", "date", "current")}
        if date.fromisoformat(tested["date"]).isoformat() != tested["date"]:
            raise ValueError(f"invalid historical date: {name}")
    if (
        card.category not in ref.CATEGORIES
        or card.kind not in ref.KINDS
        or type(card.available) is not bool
        or len(card.title) > 100
        or len(card.slogan) > 100
        or len(card.description) > 400
        or any(
            not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._+-]{0,39}", v)
            for v in (card.version, tested["version"] if tested else None)
            if v is not None
        )
        or (card.unavailable_code is None) != card.available
        or card.unavailable_code not in (None, *ref.UNAVAILABLE_CODES)
        or card.root_equivalent not in (None, *ref.ROOT_EQUIVALENT_KINDS)
        or len(card.tags) > 8
        or any(not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,23}", tag) for tag in card.tags)
        or not all(s.isprintable() for s in (name, card.title, card.slogan, card.description))
        or re.search(r"https?://|[<>{}$=\\]", card.title + card.slogan + card.description)
    ):
        raise ValueError(f"unexpected metadata: {name}")
    return card


def cases(cards, ref):
    yield {}
    for key, choices in (
        ("category", ref.CATEGORIES),
        ("kind", ref.KINDS),
        ("reason", ref.UNAVAILABLE_CODES),
        ("tested", (True, False)),
        ("tag", sorted({tag for card in cards for tag in card.tags})),
        ("query", [card.name for card in cards]),
    ):
        for choice in choices:
            yield {key: choice}
    yield {"unavailable": True}
    for query in (
        "",
        "  \t\n",
        "PASSWORD\tManager",
        "manager\u00a0PassWord",
        "password\x1cmanager",
        "manager password manager",
        "2FA hotp security",
        "SQLITE 2fauth",
        "nonexistent000",
        "⚡",
        "🥤",
        "𝘥𝘦𝘧𝘢𝘤𝘵𝘰",  # noqa: RUF001 - do not normalize the glyphs or remove spaces
        "—",
        "İ",
        "\u212auma",  # Kelvin sign lowercases to ASCII k
        "1.2.4",
        "compose",
        "docker_socket",
    ):
        yield {"query": query}
    for tag in ("", " ", "OTP", "OtP ", "oTp", "ot", "XİX", "no-such-tag"):
        yield {"tag": tag}
    yield {"tag": "OTP", "kind": "compose", "query": "2fa", "category": "security", "tested": True}
    yield {"tag": "OTP", "query": "2fa", "tested": False}
    yield {"kind": "native", "unavailable": True}
    yield {"kind": "native", "tested": True}
    yield {"reason": "archived", "query": "search", "unavailable": True}
    yield {"reason": "no_image", "kind": "native"}
    yield {"unavailable": True, "tested": True}
    yield {"unavailable": True, "tested": False}


def vector(ref, filters):
    # Same mapping as cli/commands/recipe.py:list_command. All cards here are shipped.
    params = filters.copy()
    reason = params.pop("reason", None)
    unavailable = params.pop("unavailable", False)
    results = ref.search_recipes(
        **params, unavailable_code=reason, available=False if unavailable or reason else None
    )
    return {"filter": filters, "names": [r.name for r in results]}


def records(rows):
    # One object per line keeps the projection reviewable in git.
    lines = [json.dumps(row, ensure_ascii=False, separators=(",", ":")) for row in rows]
    return ("[\n" + ",\n".join(lines) + "\n]\n").encode()


def generate(files):
    runs = json.loads(files["tested.json"])["recipes"]
    cards = []
    ref = oracle(files, cards, runs)
    for filename, data in files.items():
        if filename.endswith(".yaml"):
            cards.append(project(filename[:-5], data, ref))
    # Closed lists fail rather than silently broadening or returning no matches.
    for key, value in (("category", "AI"), ("kind", "Compose"), ("unavailable_code", "license")):
        try:
            ref.search_recipes(**{key: value})
        except ValueError as error:
            if error.args != (key,):
                raise
        else:
            raise ValueError(f"expected a rejection for {key}")
    if set(runs) - {card.name for card in cards}:
        raise ValueError("unmatched historical test")
    counts = {
        "rows": len(cards),
        "available": sum(card.available for card in cards),
        "tested": sum(card.tested is not None for card in cards),
        "current": sum(bool(card.tested and card.tested["current"]) for card in cards),
        "root_equivalent": sum(card.root_equivalent is not None for card in cards),
    }
    if tuple(counts.values()) != (440, 430, 430, 430, 9):
        raise ValueError("unexpected projection counts")
    catalog = records(vars(card) for card in ref.list_recipes())
    vectors = [vector(ref, filters) for filters in cases(cards, ref)]
    searches = records(vectors)
    manifest = {
        "format": 1,
        "origin": "shipped",
        "source_commit": COMMIT,
        "source_directory": "src/noust/recipes",
        "source_sha256": SOURCE_SHA256,
        "tested_json_sha256": sha(files["tested.json"]),
        "catalog": {"bytes": len(catalog), "sha256": sha(catalog), **counts},
        "search": {"bytes": len(searches), "sha256": sha(searches), "vectors": len(vectors)},
    }
    return {
        "data/catalog.json": catalog,
        "testdata/search.json": searches,
        "data/manifest.json": (json.dumps(manifest, indent=2) + "\n").encode(),
    }


def main():
    if not sys.flags.isolated or not sys.dont_write_bytecode:
        raise SystemExit("run under python3 -IB")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("src", type=Path)
    parser.add_argument(
        "--write", action="store_true", help="replace generated files, not the source"
    )
    args = parser.parse_args()
    for filename, content in generate(pinned(args.src)).items():
        path = PACKAGE / filename
        if path.is_symlink() or path.parent.is_symlink() or len(content) > 1024 * 1024:
            raise SystemExit(f"unexpected output: {filename}")
        if args.write:
            path.write_bytes(content)
        if bounded_read(path, len(content)) != content:
            raise SystemExit(f"generated file differs: {filename}")
        sys.stdout.write(f"{sha(content)}  {filename}\n")


if __name__ == "__main__":
    main()
