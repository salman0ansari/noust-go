# Check a fresh Noust schema without a database file

Build the [native Go CLI](GO.md#build-and-verify) with CGO enabled. Run:

```sh
"$bin" snapshot schema-check
```

No input, account, network connection or installed Noust instance is
required. This is a **self-check of the embedded reference**, not an
inspection of your current database. It does not open a caller-supplied
file, read `NOUST_DATA_DIR`, start a viewer or run Python.

## How to read the result

On success, exit 0 prints one JSON object. The following fields describe
the fresh database **only**:

| Fields | Expected value |
| --- | --- |
| `product_version`, `schema_version` | Noust 4.3.0, schema 18 |
| `application_tables`, `application_columns` | 183 tables, 1,797 columns |
| `sqlite_tables` | 1 internal table, `sqlite_sequence` |
| `indexes`, `auto_indexes` | 213 total, **including** 141 automatic and 72 explicit |
| `triggers`, `foreign_keys` | 8 triggers, 87 foreign-key edges |
| `role_definitions`, `accounts`, `grants` | 6 unassigned role definitions, 0 accounts, 0 grants |
| `structural_only`, `in_memory_only`, `installed` | true, true, false |

For reference commit `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, the
expected catalogue fingerprint is:

```text
08f2f82c6268e1a1cf5f7231ca8b89afc466f6185a25b7bfd32eb8d234753eb3
```

This SHA-256 covers the 405 ordered entries of `main.sqlite_schema`.
In rowid order, encode each row's type, name, table name and SQL in
UTF-8, substituting the empty string for null SQL and appending a NUL
byte after **each** field. Include the automatic indexes and SQLite's
sequence table. The hash does not cover row values, filesystem bytes
or physical page numbers. It is **not** a snapshot pin. Seed checks
are separate.

## What it proves

The [native check](../internal/freshschema/README.md) reproduces the
fresh-store path in `src/noust/core/store.py`, not the upgrade chain.
It builds the pinned structure and default rows inside a private SQLite
memory database, verifies the result and discards it. The initial
`default/default/production` chain consists only of labels. The schema
version row lives only in memory. No password, token, permission grant
or installer is generated.

A separate test builds the canonical v16 fixture and rehearses the two
upgrades to v18. It compares all 405 final object definitions with the
fresh path by type and name, not creation order or data. It also checks
that the fresh v18 image requires zero structural changes. This is a
fixture comparison, not an upgrade of a user's store.

The [partial schema labs](go-owner-session.md) remain separate, with
their own markers and empty ledgers. A successful fresh check does not
certify migrations, existing data, authentication, API coverage,
deployments or production readiness. The [cutover check](go-cutover.md)
is independent and remains blocked by unported behavior.

Exit 2 means invalid arguments. No database path, import, script,
driver options, output location or SQL is accepted. Exit 1 means the
check or report failed. Never treat partial stdout or a nonzero exit
as evidence. To rehearse the last two structural upgrades on a known
closed, trusted copy, see [snapshot rehearse](../internal/upgrade/README.md).

```sh
go test -mod=readonly -race -count=1 ./internal/freshschema
go test -mod=readonly -race -count=1 -run '^TestFreshSchemaConverges '^TestFreshSchemaCommand$' ./cmd/noust-go
```
 ./internal/upgrade
go test -mod=readonly -race -count=1 -run '^TestFreshSchemaCommand$' ./cmd/noust-go
```
