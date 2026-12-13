# Noust schema rehearsal

`upgrade.Rehearse(ctx, snapshot)` tests the last two **structural** migrations
on a private SQLite database in memory. **It does not upgrade a file.** The
only output is a report. There is no import path, open database handle,
installer, service control, exported database, or in-place migration API
in this package.

## What the report means

For a canonical v16 backup, the two steps are:

| Upstream release | Target | Tables created | Named indexes created | Columns added to existing tables |
| --- | ---: | ---: | ---: | ---: |
| 4.2.0 | 17 | 2 | 0 | 0 |
| 4.3.0 | 18 | 24 | 16 | 6 |

`from` and `to` refer to the in-memory run. The source keeps its original
version. Each step lists only the built-in object names that were added.
`advance: true` means the transaction also added the next ledger entry.
`advance: false` means it completed an already-stamped development build.
A complete v18 backup yields `steps: []`. This is **not** a statement about
production readiness, installation compatibility or the validity of user
data. No caller-provided schema names, values or raw SQLite errors appear
in the report.

The six additions to `approval_requests` default to NULL. Fresh v18 tables
already contain three other late columns. Where missing in supported
development layouts, the rehearsal adds `collected_backups.meta` (default
`{}`), `assistant_settings.private_host` and `assistant_proposals.template`
(both default to the empty string). It preserves existing rows and rejects
a conflicting unique index instead of deleting duplicates.

## Boundaries

* The caller must establish ownership and provenance **before** reading
  bytes. Use only a trusted, closed, standalone rollback-mode SQLite backup,
  without a live writer, WAL, journal or other sidecars. Header checks cannot
  prove this. Do not submit an untrusted SQLite image or a live database.
* Images are limited to 32 MiB. This is not a process-memory ceiling.
  SQLite copies the image, then backs it up in pages to a growable private
  database. Temporary storage and the transaction journal are in memory.
  The image can contain sensitive content even though the report does not.
* This intentionally supports only the pinned v16 structural baseline, its
  v17/v18 successors and recognized incomplete fragments. It requires the
  original ownership guards and contiguous migration stamps. It can reject
  other legitimate stores, including older upgrade paths with different
  DDL, extra objects or indexes and WAL-format backups. It does not run
  v16 role migration, prior data backfills, backups or downgrade recovery.
* The catalogue is checked before applying DDL and after rehearsal.
  SQLite quick checks and foreign-key checks must pass. Only fixed release
  SQL runs. Each version is applied and checked in its own transaction;
  failure rolls back that step. Cancellation or any failure returns no
  partial report. Even a successful run discards the entire working copy.

## Verification

Run `go test -race -count=1 ./internal/upgrade` using Go with CGO and the
bundled SQLite driver. No Python dependency is required. Tests cover the
public byte-input API, malformed ledgers, mixed schemas, missing fragments,
late-column defaults, duplicate-key failures, cancellation, and interruption
after the version insert but before commit. The interruption test verifies
that the previous step survived and retry starts there.

The fixture contains only DDL and a v16 ledger stamp. It is derived from
[`SCHEMA_SQL`](../../src/noust/core/store.py), v12–14 fragments, team
ownership guards and v16 at `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
The registry follows [v17](../../src/noust/core/schema_v17.py) and
[v18](../../src/noust/core/schema_v18.py) in fragment order. To check
the pinned hashes, apply those Python fragments on a synthetic in-memory
fixture. At each version hash the UTF-8 fields of
`SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type,name`
with a NUL after every field using SHA-256. The digests identify the
structural definitions only; they do not authenticate the backup.

## Earlier migration path: test only

The [v15 fixture](testdata/trial_v15.md) reconstructs a specific
zero-account path from pinned Python code. It runs **only in Go tests**.
There is no v15 CLI flag, data-directory lookup or caller-supplied v15
input. `Rehearse` still starts at v16 and rejects those v15 bytes.

```sh
go test -mod=readonly -race -count=1 -v -run '^TestTrialV15' ./internal/upgrade
```

Both historical role-policy choices use the same synthetic v15 inventory.
After checking the role definitions and the v16 stamp, the test applies
the ordinary v17 and v18 steps to that same in-memory copy. It compares
405 sorted schema objects to the pinned fresh v18 fixture, including
SQLite's sequence table and automatic indexes. The ledgers are not
interchangeable: this path records 13 through 18, not a lone 18 stamp.

The plain case keeps all six fresh role definitions; the split case changes
only the administrator's permission list, edit marker and original base.
Neither adds accounts or grants. A second pass at v18 must be a no-op.
This is not a migration of existing users, custom roles or real installations.
