# SPDX-License-Identifier: AGPL-3.0-or-later
"""Reference decisions from pinned Noust AST; never executes a dump or command."""
from __future__ import annotations

import ast
import base64
import gzip
import hashlib
import json
import re
import struct
import sys
import tempfile
import time
import zlib
from contextlib import contextmanager
from dataclasses import dataclass, field
from itertools import pairwise
from pathlib import Path
from types import SimpleNamespace

PINS = {
    "backup_verify": "cf2d2b12e1449654cb55603120f20ca5154225281358afd15419478da711c08c",
    "psql_script": "c7af5a027085614508b4c610ab1d684c17b9af7321903e311052bf48424801c9",
    "backups": "829a181fd14418b0a6a77cdb29208bc53c149410f9f697463e38e6fa7d782406",
    "base": "03054b676c10877126c1ff23973dc0aec2e93b14a8879aa29ab33f616286d432",
    "backup_records": "2c9c9a94b98b66e459d43cd5985d0361b80c5df5bd81eae98c7304a439870095",
    "backup_destination_files": "e7c29aac5766f052a2bbcd0d765167bb1e0aa048799a59b50f9a62d6031d8a1e",
}


class DatabaseError(Exception):
    def __init__(self, message, details=None):
        super().__init__(message)
        self.message = message
        self.details = details

    @classmethod
    def from_text(cls, text):
        return cls(str(text))


class DatabaseBackupError(DatabaseError):
    pass


class BackupError(Exception):
    pass


@contextmanager
def open_sample(path):
    yield path


class FakeRunner:
    def capture_to_file(self, words, destination, *, timeout):
        assert words[:2] == ["gzip", "-dc"] and len(words) == 3 and timeout == 3600
        try:
            raw = gzip.decompress(Path(words[2]).read_bytes())
        except (OSError, EOFError, zlib.error):
            return SimpleNamespace(success=False, stderr="detached gzip fixture refused")
        destination.write_bytes(raw)
        return SimpleNamespace(success=True, stderr="")

    def run(self, words, *, timeout):
        assert len(words) == 3 and words[:2] == ["pg_restore", "--list"] and timeout == 1800
        return SimpleNamespace(success=False, stdout="", stderr="unsupported without tool")


def reference(directory):
    trees = {}
    for name, expected in PINS.items():
        raw = (directory / (name + ".py")).read_bytes()
        assert hashlib.sha256(raw).hexdigest() == expected, name
        trees[name] = ast.parse(raw)

    def resolve_name(tree, name):
        for node in ast.walk(trees[tree]):
            if isinstance(node, (ast.ClassDef, ast.FunctionDef)) and node.name == name:
                return node
            if isinstance(node, ast.Assign) and any(
                isinstance(x, ast.Name) and x.id == name or isinstance(x, ast.Tuple) and any(
                    isinstance(e, ast.Name) and e.id == name for e in x.elts
                ) for x in node.targets
            ):
                return node
            if isinstance(node, ast.AnnAssign) and isinstance(node.target, ast.Name) and node.target.id == name:
                return node
        raise KeyError((tree, name))

    ns = dict(__name__=__name__, gzip=gzip, re=re, hashlib=hashlib, zlib=zlib, time=time,
              tempfile=tempfile, dataclass=dataclass, field=field, Path=Path, contextmanager=contextmanager, pairwise=pairwise,
              DatabaseError=DatabaseError, DatabaseBackupError=DatabaseBackupError, BackupError=BackupError,
              open_backup=open_sample, CUSTOM_FORMAT_SIGNATURE=b"PGDMP", say=lambda key, **_: key,
              now=lambda: "2026-12-15T12:00:00+00:00")
    items = {
        "psql_script": ("_ALLOWED_META", "_COPY_END", "_UNSAFE_ENCODING", "_TOKEN", "_STRING_STOP",
                        "_ESCAPE_STOP", "_COMMENT_STOP", "_ON_VALUES", "_ROUTINE_WORDS", "_COPY",
                        "_refuse", "_Scanner", "_is_copy_from_stdin", "check_plain_dump"),
        "backup_verify": ("_CHECK_TIMEOUT", "_DECOMPRESS_TIMEOUT", "_TAIL_BYTES", "_PG_HEAD",
                          "_PG_TAIL", "_TAR_MAGIC_OFFSET", "_TAR_MAGIC", "_TEMP_NAME", "DumpCheck",
                          "RestoreTest", "_fail", "_plain_copy", "_tail", "_head", "_postgres_format",
                          "_list_archive", "_check_postgresql", "check_dump", "_check_plain", "restore_test"),
        "base": ("OWN_DUMP_OPTIONS", "backup_format"),
        "backup_records": ("STATUS_OK", "STATUS_FAILED", "MAX_EVIDENCE", "bound_evidence", "DumpRecord"),
        "backup_destination_files": ("_CHUNK", "file_sha256"),
        "backups": ("_check",),
    }
    header = ast.parse("from __future__ import annotations").body
    body = [resolve_name(tree, name) for tree, names in items.items() for name in names]
    unit = ast.fix_missing_locations(ast.Module(body=header + body, type_ignores=[]))
    exec(compile(unit, "<pinned Noust backup AST>", "exec"), ns)
    ns["_CHECKERS"] = {"postgresql": ns["_check_postgresql"]}
    ns["DumpView"] = lambda a, b: SimpleNamespace(info=a, name=a.path.name, record=b)
    return ns


def postgres(rows, *, restricted=False):
    top = ["--", "-- PostgreSQL database dump", "--"]
    bottom = ["\\.", "", "-- PostgreSQL database dump complete"]
    if restricted:
        top += ["\\restrict FixtureToken42"]
        bottom += ["\\unrestrict FixtureToken42"]
    return ("\n".join(top + ["SET client_encoding = 'UTF8';", "SET standard_conforming_strings = on;", "",
                      "CREATE TABLE public.noust_fixture_rows (", "    id integer NOT NULL,",
                      "    label text", ");", "", "COPY public.noust_fixture_rows (id, label) FROM stdin;",
                      *rows, *bottom]) + "\n").encode()


def deflated(raw):
    assert len(raw) < 65536
    # Deterministic stored deflate block, no gzip executable or compressor
    # version assumptions when generating input bytes.
    return bytes.fromhex("1f8b08000000000000ff") + b"\1" + struct.pack("<HH", len(raw), 65535 - len(raw)) + (
        raw + struct.pack("<II", zlib.crc32(raw), len(raw))
    )


def dump_row(name, plain, *, compression="plain", stored=None, rows=None, count=None,
             checksum="recorded", size_delta=0, go_error="", stricter="", expanded_size=None):
    rows = list(rows or [])
    if stored is None:
        stored = deflated(plain) if compression == "gzip" else plain
    return dict(name=name, stored=base64.b64encode(stored).decode(), checksum=checksum, size_delta=size_delta,
                compression=compression, expanded=len(plain) if expanded_size is None else expanded_size,
                count=len(rows) if count is None else count, go_error=go_error, stricter=stricter, rows=rows)


def test_vectors():
    labels = [{"id": 7, "label": "fixture\tlabel"}, {"id": 9, "label": None},
              {"id": 11, "label": ""}, {"id": 14, "label": "fixture\\N—ok"}]
    body = postgres(["14\tfixture\\\\N—ok", "9\t\\N", "7\tfixture\\tlabel", "11\t"], restricted=True)
    plain = postgres(["7\tfixture"])
    row = [{"id": 7, "label": "fixture"}]
    zipped = deflated(body)
    bad_checksum = zipped[:-8] + bytes([zipped[-8] ^ 1]) + zipped[-7:]
    return [
        dump_row("typed_rows", body, rows=labels),
        dump_row("gzip_typed_rows", body, rows=labels, compression="gzip"),
        dump_row("crlf_copy", body.replace(b"\n", b"\r\n"), rows=labels),
        dump_row("empty_copy", postgres([])),
        dump_row("gzip_empty_copy", postgres([]), compression="gzip"),
        dump_row("one_sample", plain, rows=row),
        dump_row("footer_missing", plain.replace(b"-- PostgreSQL database dump complete\n", b""), rows=row, go_error="shape"),
        dump_row("header_missing", plain.replace(b"-- PostgreSQL database dump\n", b"-- A fixture\n"*200, 1),
                 rows=row, go_error="shape"),
        dump_row("nul_refused", plain.replace(b"fixture\n", b"fixture\x00\n"), rows=row, go_error="shape"),
        dump_row("nonfixture_meta_line", plain.replace(b"SET client_encoding", b"\\echo only-a-fixture\nSET client_encoding"),
                 rows=row, go_error="profile"),
        dump_row("plaintext_hash_changed", plain, rows=row, checksum="wrong", go_error="evidence"),
        dump_row("gzip_hash_changed", plain, compression="gzip", rows=row, checksum="wrong", go_error="evidence"),
        dump_row("missing_declared_digest", plain, rows=row, checksum="absent", go_error="metadata",
                 stricter="Upstream can learn a missing checksum; this review requires a pre-existing pin."),
        dump_row("recorded_plain_size_wrong", plain, rows=row, size_delta=1, expanded_size=len(plain)+1, go_error="evidence",
                 stricter="Upstream updates recorded size; this review requires the declared size."),
        dump_row("recorded_expanded_size_wrong", plain, compression="gzip", expanded_size=len(plain)+1,
                 rows=row, go_error="codec", stricter="This bounded profile pins expanded size."),
        dump_row("truncated_gzip", body, rows=labels, compression="gzip", stored=zipped[:-4], go_error="codec"),
        dump_row("bad_gzip_crc", body, rows=labels, compression="gzip", stored=bad_checksum, go_error="codec"),
        dump_row("trailing_member", body+b"\n", rows=labels, compression="gzip",
                 stored=zipped+deflated(b"\n"), go_error="codec", stricter="One exact gzip member only."),
        dump_row("trailing_gzip_pad", body, rows=labels, compression="gzip",
                 stored=zipped+b"\x00", go_error="codec", stricter="No bytes after the single gzip member."),
        dump_row("gzip_magic_wrong", body, rows=labels, compression="gzip", stored=body, go_error="codec"),
        dump_row("copy_unclosed", plain.replace(b"\\.\n", b""), rows=row, go_error="profile",
                 stricter="Require a real COPY terminator, not just text in the tail."),
        dump_row("duplicate_id", postgres(["7\ta", "7\tb"]), count=2, go_error="profile",
                 stricter="Require unique positive fixture IDs."),
        dump_row("wrong_row_count", plain, count=2, go_error="evidence", stricter="Pin the typed row count."),
        dump_row("negative_id", postgres(["-7\tfixture"]), count=1, go_error="profile",
                 stricter="Require positive 32-bit fixture IDs."),
        dump_row("unsupported_copy_escape", postgres(["7\tfixture\\q"]), count=1, go_error="profile",
                 stricter="Do not guess unknown COPY escape semantics."),
        dump_row("opaque_sql_not_executed", plain.replace(b"-- PostgreSQL database dump complete", b"SELECT 42;\n-- PostgreSQL database dump complete"),
                 rows=row, go_error="profile", stricter="Only the fixed schema and COPY grammar are recognized."),
        dump_row("not_a_full_table", b"-- PostgreSQL database dump\n-- PostgreSQL database dump complete\n", go_error="profile",
                 stricter="A header and trailer alone do not describe this sample."),
        dump_row("inconsistent_restriction_pair", body.replace(b"\\unrestrict FixtureToken42", b"\\unrestrict AnotherFixture"),
                 rows=labels, go_error="profile", stricter="Require exact pairing on the inert fixture."),
        dump_row("unsupported_custom", b"PGDMP fixture metadata", go_error="format"),
        dump_row("unsupported_tar", b"a"*257+b"ustar bounded fixture", go_error="format"),
    ]


def checked(ns, row):
    with tempfile.TemporaryDirectory(prefix="noust-db-oracle-") as tmp:
        d = Path(tmp)
        path = d / ("backup.sql.gz" if row["compression"] == "gzip" else "backup.sql")
        stored = base64.b64decode(row["stored"])
        path.write_bytes(stored)
        manager = SimpleNamespace(engine_type="postgresql", ENGINE_NAME="postgresql", BACKUP_DIR=d, instance=None,
                                  runner=FakeRunner(), _ensure_private_directory=lambda _: None)
        info = SimpleNamespace(path=path, engine="postgresql", database="noust_fixture", size=len(stored))
        old = {"absent": None, "recorded": ns["file_sha256"](path), "wrong": "a" * 64}[row["checksum"]]
        record = ns["DumpRecord"]("postgresql", path.name, "noust_fixture", size=len(stored)+row["size_delta"], sha256=old)
        service = SimpleNamespace(manager=lambda _: manager)
        checker = SimpleNamespace(service=service, records=SimpleNamespace(save_dump=lambda x: x),
                                  _audit=lambda *_a, **_kw: None)
        observed = ns["_check"](checker, ns["DumpView"](info, record)).record
        return dict(ok=observed.verify_status == "ok", method=observed.verify_method,
                    observed_size=observed.size, original_digest=observed.sha256, name_hint=ns["backup_format"](path),
                    detected_plain_format=ns["_postgres_format"](path) if row["compression"] == "plain" else None)


class FakeRestore:
    def __init__(self, mode):
        self.current = False
        self.mode = mode
        self.trace = []

    def database_exists(self, name):
        assert name.startswith("noust_verify_")
        self.trace.append("exists")
        return self.mode == "collisions" or self.current

    def restore(self, name, path, **kw):
        assert name == "noust_verify_000000ab" and path == Path("synthetic.sql")
        assert kw == dict(drop_existing=False, safety_backup=False, isolated=True, as_superuser=True)
        self.trace.append("load")
        if self.mode == "load_aborted":
            raise DatabaseError("recording fake refused load")
        self.current = True

    def get_database_info(self, name):
        assert name == "noust_verify_000000ab"
        self.trace.append("read_back")
        return SimpleNamespace(tables=1)

    def drop_database(self, name, *, force):
        assert self.current and force and name == "noust_verify_000000ab"
        self.trace.append("drop_own_temporary")
        if self.mode == "cleanup_failure":
            raise DatabaseError("recording fake refused cleanup")
        self.current = False


def restore_reference(ns):
    ns["temporary_name"] = lambda: "noust_verify_000000ab"
    out = {}
    for mode in ["loaded", "collisions", "load_aborted", "cleanup_failure"]:
        manager = FakeRestore(mode)
        trial = ns["restore_test"](manager, Path("synthetic.sql"))
        out[mode] = dict(ok=trial.ok, trace=manager.trace, database_left=manager.current)
    return out


if __name__ == "__main__":
    ns = reference(Path(sys.argv[1]))
    cases = test_vectors()
    for c in cases:
        c["python"] = checked(ns, c)
    print(json.dumps(dict(cases=cases, reference_restore=restore_reference(ns)), sort_keys=True, separators=(",", ":")))
