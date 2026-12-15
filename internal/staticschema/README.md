# Static application schema, in memory only

`staticschema.Bootstrap(ctx, conn)` creates **16 of 183** application tables
on a caller-owned, never-used SQLite `:memory:` connection. It composes the
[11 owner tables](../ownerschema) with the five empty tables below. It never
opens a database, adopts existing data, deploys an app or handles credentials.

Use a private, unshared connection with `foreign_keys=ON`, `temp_store=MEMORY`
and the standard in-memory journal. Keep the handle exclusive and close both
connection and pool when finished. SQLite metadata alone cannot prove a
memory cache is unshared. Do not export the database or treat it as a server
installation.

The owner initializer runs first. Its `NOS1` stage commits independently;
the static objects and `NSS1` marker then commit together in a second
transaction. On any error, discard the disposable handle. A failed second
stage can leave the owner stage, but never returns a usable result. Even a
valid pre-existing `NOS1` or `NSS1` database is rejected. Success reports
`Partial: true`, leaves `schema_version` empty and keeps `user_version` at
zero. `SourceVersion: 18` identifies the reference, not a migration stamp.

## What the five tables enforce

| Table | Columns | Indexes | Foreign keys | Behavior |
| --- | ---: | ---: | ---: | --- |
| apps | 40 | 3 | 2 | Unique domain; optional project and environment |
| sites | 16 | 3 | 3 | Optional app; deleting a linked app removes its site |
| deployments | 22 | 1 | 0 | History survives app deletion; status and origin checks |
| releases | 7 | 2 | 1 | Release IDs are unique within an app; status check |
| domains | 8 | 3 | 1 | Globally unique hostname; at most one primary per app, aliases and redirects allowed |

The 12 indexes include four auto-indexes. Four additional triggers on
`apps` and `sites` check that a supplied environment belongs to the supplied
project on insert and owner changes. They do not imply ownership is required
or that a site's owner is identical to its linked app. Inserting an app
alone does not create a primary domain. These are DDL guarantees, not
application validation or authorization. The path, key and certificate
columns are declarations only. No service, site configuration history, job,
file, traffic, TLS or deployment behavior is provided. See the
[167 omitted tables](testdata/excluded.txt).

## Compatibility proof

The reference is `NoustStore._create_fresh_schema` in
`src/noust/core/store.py` at `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
An isolated Python SQLite memory run created all 183 application tables,
excluding SQLite's own sequence table. [The 36 DDL statements](schema.sql)
preserve the original relative order within this group. The owner stage runs
earlier here than some of those statements in the full installation. No
backfills are needed because the new tables contain no rows.

- The [reference](testdata/fresh.json) includes the 21 object names in
  `sqlite_schema` row order. Before committing, Go compares a SHA-256 digest
  over those rows' type, name, table name and SQL, with null SQL mapped to
  empty text and every UTF-8 field terminated by a zero byte. A SQLite build
  that rewrites those definitions differently will fail closed.
- Per-table SHA-256 values cover compact UTF-8 JSON arrays of ordered
  `table_xinfo`, `index_list`, each `index_xinfo`, and `foreign_key_list`.
- The same [57 synthetic operations](testdata/probes.sql) run in a rolled-back
  transaction on both schemas. Tests compare SQLite extended result codes
  (including 24 expected constraint failures) and 14 ordered snapshots.
  For clock defaults the trace checks formatting and equality, not wall time.
- Fault injection covers the second transaction from begin through commit,
  including a skipped trigger, a skipped marker, and cancellation.

The Go tests use only the checked-in reference and the project's SQLite
driver. They do not invoke Python, the sealed edit demo, the CLI or a server.

```sh
go vet ./internal/ownerschema ./internal/staticschema
go test -race -shuffle=on -count=3 ./internal/ownerschema ./internal/staticschema
```
