# Verify and rehearse one PostgreSQL backup sample

`noust-db-backup-fixture` is a standalone Go command for a
**disposable synthetic PostgreSQL plain-dump projection**. It compares
the declared backup metadata with the actual stored bytes, validates the
gzip envelope when present, and recognizes one bounded COPY table.

A rehearsal imports only the parsed `id` and `label` values into an
anonymous SQLite database using fixed parameterized statements. The
backup's SQL is **never executed**. The command checks the actual
re-read rows and SQLite integrity before writing a new sample snapshot
and receipt. It does not connect to PostgreSQL, inspect an account or
existing backup directory, invoke a converter or service, contact storage,
schedule retention, or remove any backup.

## Offline example

Run as an ordinary user on Linux with CGO and the existing Go dependencies:

```sh
parent=$(mktemp -d /tmp/noust-db-demo.XXXXXXXX)
back="$parent/noust-pg-backup-demo"
out="$parent/noust-pg-rehearsal-demo"

noust-db-backup-fixture seed --output "$back" --encoding gzip
noust-db-backup-fixture verify --root "$back"
# Review the report and copy review_sha256 to REVIEW before rehearsal.
noust-db-backup-fixture rehearse --root "$back" --expect "$REVIEW" --output "$out"
# Copy receipt_sha256 to RECEIPT for independent readback.
noust-db-backup-fixture readback --root "$out" --expect "$RECEIPT"
```

Use `--encoding plain` for the uncompressed equivalent. The seed is a
fixed demonstration, not a dump command. A source is a private,
owner-only pair of `metadata.json` and the exact declared
`noust_fixture_YYYYMMDD_HHMMSS.sql[.gz]`. Metadata describes the
synthetic database, origin, shape, exact sizes, expected row count, and
SHA-256 of the stored bytes. Both new directories must be empty names
beneath a private 0700 parent under `/tmp`. No links, non-private files,
nested/adopted release roots or existing targets. This is not a security
boundary against the private filesystem owner.

Verification recognizes the PostgreSQL header and completion trailer,
then requires the exact synthetic table declaration and one properly
terminated COPY block. Positive unique 32-bit IDs, nullable UTF-8 text,
empty text and the standard basic COPY backslash escapes are supported.
A paired pg_dump restrict/unrestrict prelude is optional. Arbitrary
statements, unknown escapes, archive formats and other tables are
refused, not treated as SQL to be run. Limits: 512 KiB stored, 1 MiB
expanded, 512 rows, 256 bytes of decoded text per row. A gzip backup
must be a single complete stream with no extra bytes.

Stale metadata, lost bytes or an old review cannot publish a rehearsal.
The private output contains `restored.sqlite` and a canonical
`receipt.json`, written last. A partial directory is not a completed
rehearsal and is not adopted on retry. Readback requires the exact receipt
digest, checks the actual snapshot bytes, and can run without the dump
source; it does not open an on-disk database in SQLite. Only the exact
in-memory built sample was passed to SQLite. The receipt verifies an
observed local result, not backup authorship or a real PostgreSQL restore.

See the [reference checks](../../internal/dbbackupfixture/README.md).
Real PostgreSQL engines and dump options, ownership/ACL lifecycle,
version compatibility, isolation/cleanup against a live engine,
sealed/remote metadata, and coordinator recovery still need separate
proof. The Go retention preview and existing app archive staging are
unchanged.
