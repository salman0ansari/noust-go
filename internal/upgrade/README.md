# Noust schema rehearsal

`upgrade.Rehearse(ctx, snapshot)` tests the last two **structural** migrations
on a private SQLite database in memory. **It does not upgrade a file.** The
only output is a report. It never accepts a pathname or open DB handle.
The separate fixture-only materialization workflow below writes a new
copy, never changes the rehearsal behavior, and does not implement an
installer, service control or in-place migration.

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

The rehearsal baseline fixture contains only DDL and a v16 ledger stamp. It is derived from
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

## Write a sealed v18 copy from the synthetic v17 fixture

`snapshot upgrade-copy` runs the fixed 4.3.0 structural step in native Go,
using one of three exact built-in raw SHA-256 pins. This example starts at
v17. The included [synthetic fixture](testdata/upgrade_copy_v17.db.gz)
contains a fictional app (`migrating.example.test`), owner scope, alias, tag
and approval sample; it has no user credentials. The [independent Python
reference](testdata/upgrade_copy_v17.expected.json) records the logical
before/after catalogue and content, not a claim the two engines write
byte-identical SQLite files.

Use an ordinary Linux amd64/arm64 account on a trusted local filesystem.
From the repository root, with `$bin` pointing to a built native binary:

```sh
umask 077
lab=$(mktemp -d)
gzip -dc internal/upgrade/testdata/upgrade_copy_v17.db.gz > "$lab/snapshot.db"
chmod 0400 "$lab/snapshot.db"
pin=488c2a0f93985cb95d4456957aa695b487d0939cc00fba4c6fd61e39cc28c6e0
"$bin" snapshot upgrade-copy --root "$lab/v18" --from "$lab/snapshot.db" --sha256 "$pin"
NOUST_DATA_DIR="$lab/v18" "$bin" list --tag violet --json
sha256sum "$lab/snapshot.db" "$lab/v18/state/noust.db"
```

### Start with the pinned synthetic v16 fixture instead

Use a new private `lab` and the [v16 fixture](testdata/upgrade_copy_v16.db.gz).
It contains the same fictional app; the [independent Python reference](testdata/upgrade_copy_v16.expected.json)
records the logical v16, v17 and v18 schemas. Use this input preparation
instead of the v17 example above:

```sh
umask 077
lab=$(mktemp -d)
gzip -dc internal/upgrade/testdata/upgrade_copy_v16.db.gz > "$lab/snapshot.db"
chmod 0400 "$lab/snapshot.db"
pin=e942a2f83a0321d23df8f571f0bf0bb2660a57efd9c6af15af8144b1bff75166
"$bin" snapshot upgrade-copy --root "$lab/v18" --from "$lab/snapshot.db" --sha256 "$pin"
```

The Go code verifies the strict v16 baseline, commits v17 on the private
in-memory copy and verifies it again before applying v18. Only the final
v18 image is ever written; the intermediate v17 is not an on-disk
checkpoint. The report and seal identify the actual starting version.

### Start with the pinned zero-account v15 fixture

The [v15 fixture](testdata/upgrade_copy_v15.db.gz) has no apps, accounts,
scope bindings, grants or custom roles. It contains one fictional ownership
chain, `default/default/production`. The [reference JSON](testdata/upgrade_copy_v15.expected.json)
and [pre-port oracle notes](testdata/upgrade_copy_v15.md) record independent
Python observations; Python is not invoked by the Go command.

```sh
umask 077
lab=$(mktemp -d)
gzip -dc internal/upgrade/testdata/upgrade_copy_v15.db.gz > "$lab/snapshot.db"
chmod 0400 "$lab/snapshot.db"
pin=d0be571eeea6a644709ae929266582926f140ae42e6412e63cf60dd76d999a59
"$bin" snapshot upgrade-copy --root "$lab/v18" --from "$lab/snapshot.db" --sha256 "$pin"
NOUST_DATA_DIR="$lab/v18" "$bin" list --json
```

The separate v15 path applies the plain v16 seed (six unassigned built-in
role definitions), then the existing v17 and v18 transactions. It verifies
the entire catalogue and exact fixture population at each step, retains
historical ledger rows 13–15 and the original ownership chain, and reopens
the sealed v18 copy to prove the native inventory is still app-free. No
host role policy is consulted. The intermediate images remain in memory.

### Publication and recovery

The new root must not exist, and it must be a sibling of the closed
`snapshot.db` in the same owner-only 0700 directory. Aliases, hardlinks,
sidecars, WAL images, another hash, and a previously used output root
are refused. The input stays at its original path, mode, schema and byte
digest. Do not supply a live database, real account backup, or any
database other than these three exact synthetic fixtures in default mode. This command does not consult `NOUST_DATA_DIR`;
the read-only `list` example explicitly points there only after success.

The only published files are the standalone `state/noust.db` and a
`.noust-upgrade-copy-v1` receipt. Both are 0400, in 0700 directories.
The receipt binds the directory identities and input/output digests; it
is not a signature or a credential. The staged copy is reopened and
checked for the v18 catalogue, ledger, SQLite integrity, foreign keys
and actual inventory readability. Files and directories are synced
before a whole-tree no-replace rename, and the parent is synced before
success is reported. Output contains only version and digest metadata.

A failure before publication does not replace or create the requested
output. Abrupt termination can leave a hidden staging directory that
later invocations do not adopt or remove. A sync or report failure after
the rename may leave the complete requested root: verify the result
before retrying, and use a different absent output name. This is not a
power-loss guarantee on unsupported filesystems or protection against
another process with the same UID. There is no live upgrade, automatic
adoption or in-place downgrade. The unchanged v15, v16 or v17 input is the prior copy.

## Rebuild a trusted synthetic v17 owner-only copy

`snapshot upgrade-copy` also accepts the trailing opt-in
`--profile synthetic-v17-owners`. This is a separate profile, not a way
to import, install, or upgrade a real database. Default mode still accepts
only its three byte-pinned fixtures.

Use a trusted, deliberately synthetic v17 rollback-mode SQLite image of
at most 8 MiB, with the complete canonical catalogue (including automatic
indexes) and ledger `[16,17]`. Place it as the same-owner 0400
`snapshot.db` in a private 0700 parent and supply its lowercase SHA-256.
As in default mode, the output sibling must not exist. The input cannot
be a symlink, hardlink, active writer, WAL-mode database, or have sidecars.

Admitted inputs have 1–4 teams, 1–12 projects and 1–24 environments.
Every team owns at least one project, and every project has exactly one
`production` / `Production` environment. Other slugs start with
`fixture-` and have 1–32 lowercase ASCII alphanumeric/hyphen suffix
characters, with alphanumeric ends. Other names start with `Fixture `,
use ASCII letters, digits, spaces or hyphens, have alphanumeric suffix
ends, and are at most 64 bytes. IDs are positive and capped at 1,000,000.
Creator identities must be null, owner creation times must be finite
REAL values in `[1740000000,1740003600)`, and sequences are restricted to
the three owner tables. Every other table must be empty, including apps,
accounts, roles, grants, settings and credential tables.

For the bundled compact [test fixture](testdata/upgrade_profile_v17.md):

```sh
umask 077
lab=$(mktemp -d)
gzip -dc internal/upgrade/testdata/upgrade_profile_v17_compact.db.gz > "$lab/snapshot.db"
chmod 0400 "$lab/snapshot.db"
pin=8ac1b841e89d2500558ac7c0b15769f0ab39aadc10b3850b57c31ae1d60690e3
"$bin" snapshot upgrade-copy --root "$lab/v18" --from "$lab/snapshot.db"   --sha256 "$pin" --profile synthetic-v17-owners
```

The source is read only in a restricted private SQLite connection. The
writable working database is rebuilt from reviewed DDL, using only the
typed allowed rows, original ledger times and owner sequence numbers.
Unallocated source pages, deleted bytes and unrelated rows are not
copied. The fixed v18 transaction then applies. The sealed copy is
reopened and checked again for the whole v18 catalogue, exact owner graph,
empty app inventory and SQLite integrity. Both source and result are
pinned by the same six-field output report used by default mode.

SQLite still has to parse the supplied file's metadata. This is not a
sandbox for arbitrary uploads or a general-purpose data sanitizer: the
input must be trusted and intentionally constructed for this profile.
No live state is adopted, modified or installed.
