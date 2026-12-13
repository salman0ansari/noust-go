# Checking the fresh Noust schema

`freshschema.Check(ctx)` answers one question: **does this Go build recreate
the fresh Noust 4.3.0 SQLite structure and initial catalogue?** It builds an
unshared `:memory:` database, validates it, then closes the connection and
pool before returning aggregate counts and a public structure fingerprint.
It accepts no database, path, SQL, credentials or account details.

It does **not** inspect an existing server, import data, install a database,
migrate older versions, configure login or prove that each operation behaves
like Python. It is separate from the intentionally smaller `NOS1` and `NSS1`
fixtures and the sealed edit demo. It cannot resume or export any of them.

For a separate workflow, [snapshot trial](../../docs/go-owner-trial.md)
verifies a new private database in exactly the same way, then makes a
synthetic registration in a second transaction. Both the fresh seeds
and the trial data disappear before the command returns. The original
`Check` function performs no registration.

## What is checked

| Fresh SQLite catalogue | Count |
| --- | ---: |
| Application tables | 183 |
| SQLite's internal sequence table | 1 |
| Application columns | 1,797 |
| Indexes, including 141 automatic and 72 named | 213 |
| Foreign key edges | 87 |
| Ownership triggers | 8 |

One transaction executes [the projected trace](fixture.sql): 328 DDL
statements and nine public seed inserts. The only initial hierarchy is
`default` → `default` → `production`. The six roles, including the protected
owner definition, are unassigned. No accounts, grants or credentials are
created. Credential-related columns are declarations only.

The embedded SQL omits a version insert. The checker binds version 18 to a
single row **only in this private transaction**. Before committing, it checks
the ordered catalogue, seed contents, row-change total, foreign keys and
SQLite integrity. Failure returns a zero report and the database is discarded.
There is no fallback to a partial schema or a persisted file. If the SQLite
driver is unavailable, the check returns `ErrCheck`, not a success report.

## Reference and reproducibility

The source is `NoustStore._create_fresh_schema` in
`src/noust/core/store.py` at `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
The [reference data](testdata/fresh.json) came from the complete Python
bootstrap using SQLite 3.53.1, a fresh private in-memory transaction, foreign
keys enabled and a fixed Python UNIX time of 1740000000.125. The trace kept
the actual DDL and the three hierarchy and six role inserts in original
order. Read-only probes and empty-table backfills were left out. A second
memory replay matched the original catalogue and seeds before rollback.

The report fingerprint is SHA-256 over all 405 rows of:

```sql
SELECT type, name, tbl_name, coalesce(sql, '')
FROM main.sqlite_schema ORDER BY rowid;
```

Each UTF-8 field is followed by one zero byte. This includes SQL checks,
default expressions, trigger bodies, partial indexes, automatic indexes and
`sqlite_sequence`. It excludes physical page numbers, row contents and time.
A SQLite build that rewrites those definitions differently is rejected.

Separately, the tests compare each table's ordered `table_xinfo`,
`index_list`, corresponding `index_xinfo` arrays and `foreign_key_list`
against SHA-256 digests of compact UTF-8 JSON arrays. They compare row counts
for all 184 tables, each seeded row (including exact permission lists), and
the sequence state. The version's SQLite-generated timestamp is checked for
datetime format, not equality to a particular instant.

The Go tests need no Python, network or external database. They exercise
parallel checks, refusal of non-fresh handles, ignored statements, early and
late cancellation, and rollback through commit failure.

```sh
go vet ./internal/freshschema
go test -race -shuffle=on -count=3 ./internal/freshschema
CGO_ENABLED=0 go test ./internal/freshschema
```
