# Fresh owner schema, in memory only

`ownerschema.Bootstrap(ctx, conn)` initializes the owner and membership
portion of Noust 4.3's fresh schema. It is not a server installer, tenant
migration, identity provider or authentication check. No accounts or grants
are created. The result names the starting team, project and environment,
not a privileged user.

## Caller contract

Use a new private, unshared SQLite `:memory:` connection with foreign keys
enabled, `PRAGMA temp_store=MEMORY`, and the standard in-memory journal.
Keep exclusive ownership, pass the same `*sql.Conn` throughout, and close
it and its pool when done. There is no path, export, import or CLI API.
Never attach other databases, share the memory cache or reuse these rows
as a server installation. SQLite's connection metadata does not prove
that an unnamed memory database is unshared.

The function refuses named files, extra schemas, existing transactions,
prior objects, previous version markers and disabled checks. It verifies
the blank state before and inside `BEGIN IMMEDIATE`. A failed statement
or cancellation rolls back the schema, defaults and marker together; a
failure to begin never rolls back a caller's transaction. Discard the
disposable connection if its state is uncertain after a driver failure.

## Included definitions

The [DDL](schema.sql) follows the ordered Python fresh-store projection:

- Ledger and account: `schema_version`, `accounts` (including the later
  nullable email column). Credential-related columns exist only to preserve
  the schema; there is no credential handling.
- Membership: `teams`, `team_members`, `projects`, `environments`,
  `account_active_team`.
- Role metadata: `custom_roles`, `access_bindings`, `roles`, `account_roles`.

That is **11 of 183** application tables, excluding SQLite's internal
sequence table. [The 172 omitted tables](testdata/excluded.txt) include
the application, site, database, backup and identity-provider stores.
Resource ownership triggers on the omitted tables, enrollment, upgrades,
and data backfills are out of scope.

The new hierarchy is `default` → `default` → `production`. The
[catalogue](roles.sql) holds the five shipped role definitions and the
protected owner definition, **all unassigned**. Unlike the complete
Python install, this projection keeps the version ledger empty and sets
SQLite application ID `NOS1`. The result states `Partial: true` and
`SourceVersion: 18`; those describe its reference, not a migration stamp.

## Reference and checks

The [fixture](testdata/fresh.json) was measured from Python
`NoustStore._create_fresh_schema` at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e` with a disposable in-memory
transaction, foreign keys on and UNIX time fixed at 1740000000.125.
It includes the real v12–14, v16–18 installation steps, default hierarchy
and role seeding, projected after initialization. No Python interpreter
or live database is used by the Go tests.

The catalogue digest covers selected `sqlite_schema` rows
(type, name, table name, SQL) in original row order. Per-table digests
cover ordered `table_xinfo`, `index_list`, each corresponding `index_xinfo`
and `foreign_key_list`. The role digest includes every column in original
order. Digests are SHA-256 over compact UTF-8 JSON arrays. Tests also
compare effective non-secret defaults on synthetic rows, uniqueness,
checks, cascades and rollback/retry on index, seed, cancellation and
commit failures.

```sh
go vet ./internal/ownerschema
go test -race -shuffle=on -count=3 ./internal/ownerschema
```
