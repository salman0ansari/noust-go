"""Build an offline, schema-18 Noust inventory. Run in an empty private directory only."""

from __future__ import annotations

import os
import sqlite3
from contextlib import closing
from pathlib import Path

N_APPS = 12
PER_APP = 3


def main() -> None:
    root = Path.cwd()
    if (
        os.geteuid() == 0
        or Path(os.environ["NOUST_DATA_DIR"]) != root
        or Path(os.environ["HOME"]) != root
        or any(root.iterdir())
    ):
        raise SystemExit("Use an empty temporary HOME=NOUST_DATA_DIR=cwd as an ordinary user.")
    os.umask(0o077)
    for subdir in ("config", "state", "tmp", "log", "backups"):
        (root / subdir).mkdir()

    from noust.core.app_tags import AppTags
    from noust.core.store import App, get_store

    db = root / "state" / "noust.db"
    store = get_store(db)
    for i in range(1, N_APPS + 1):
        domain = f"site{i:02}.example.test"
        store.create_app(
            App(
                domain=domain,
                app_type="static",
                is_static=True,
                status="running",
                app_path=f"/srv/example/{domain}",
                source=f"https://git.example.test/{domain}.git",
                branch="main",
                ssl_enabled=False,
            )
        )
        AppTags(store).set(domain, ["static", "blue" if i % 2 else "green"])
        for j in range(PER_APP):
            row = store.record_deployment_start(
                domain,
                ("cli", "panel", "webhook")[j],
                git_commit=f"{i * 100 + j:040x}",
                git_branch="main",
            )
            store.finish_deployment(row, "success")
    store.close()
    # Stable public payloads, independent of wall-clock or host timezone.
    with closing(sqlite3.connect(db)) as conn, conn:
        for table in ("apps", "app_tags", "domains"):
            conn.execute(f"UPDATE {table} SET created_at='2026-01-01T00:00:00+00:00'")
        conn.execute("UPDATE apps SET updated_at=created_at")
        conn.execute("""UPDATE deployments SET
          started_at=printf('2026-01-02T00:%02d:00+00:00',id),
          finished_at=printf('2026-01-02T00:%02d:05+00:00',id), duration_s=5.0""")
        assert conn.execute("PRAGMA integrity_check").fetchone() == ("ok",)
    db.chmod(0o600)
    assert list(db.parent.glob("noust.db-*")) == []


if __name__ == "__main__":
    main()
