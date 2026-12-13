# What the v15 rehearsal proves

This is one synthetic migration path at Noust
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, **not** a claim about an
independently checked 4.0 release tag or arbitrary v15 stores. The ordinary
`Rehearse` function still refuses v15. The test-only helper
`RehearseV15(ctx, splitRoles)` accepts only a simulation mode, not bytes,
paths, account data, SQL or credentials. The internally generated image and working copy stay in memory.
A failure yields no partial result.

The [Python oracle](trial_v15.py) uses only the DDL from upstream
`tests/test_teams_migration.py::create_v13_store`. It starts at ledger 13 and
runs the original `NoustStore._run_migrations` with the original transaction
boundaries. Denying the first v16 CREATE leaves the committed 13,14,15
ledger, the default ownership chain and nothing else. Resuming until the first
v17 CREATE yields 13,14,15,16. The oracle supplies the compliance choice to
`roles_backfill.run_at_store` and fixes UNIX time at 1740000000.125.
No actual host policy or account is inspected.

V15 has 142 application tables, 51 named indexes, 83 foreign-key edges and
eight ownership triggers. V16 adds 15 tables, five named indexes and two
edges. Both catalogues include SQLite's sequence table and all auto-indexes
in their fingerprints: SHA-256 of the UTF-8 fields of
`SELECT type,name,tbl_name,coalesce(sql,'') FROM sqlite_schema ORDER BY rowid`,
each followed by a zero byte. The Go fixture reuses the matching prefix and
suffix of [v16.sql](v16.sql), not a re-labelled v16 database. This checks
definitions, not physical page layout, schema cookies or ledger wall times.

Both modes initialize six **unassigned** definitions. Split mode preserves
the narrower administrator definition and the original permission list
as its base. All role columns, in row order, are compared via SHA-256 of
compact UTF-8 JSON arrays. Accounts, custom definitions, existing bindings,
any other data, variant catalogues and alternative ledgers are outside this
proof. No assignment, promotion or credential migration is implemented.

From the repository root, with a trusted pinned Python source tree:

```sh
d=internal/upgrade/testdata
python -IB "$d/trial_v15.py" src | cmp - "$d/trial_v15.sql"
go test -race -count=1 ./internal/upgrade
```

The script checks the full pinned Python source-set digest before importing
Noust. Python is not invoked by the native rehearsal or Go tests.
