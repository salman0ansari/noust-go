# PostgreSQL verification reference

Pinned Python source: Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
The Python implementation detects plain vs. custom/tar by actual bytes,
then checks an allowed psql script and the pg_dump header/trailer for a
plain dump. It records the stored SHA-256. Its separate restore test
chooses an unused temporary database, loads into that chosen name and
reports cleanup failure rather than certifying a leftover as clean.

This Go fixture ports the stored-checksum and bounded plain-data
projection, not the psql lexer or PostgreSQL engine. The deliberately
smaller, inert COPY grammar accepts only the fixed sample schema. The
actual rehearsal loads typed rows through a fixed SQLite transaction,
reads their exact digest back, checks engine integrity, and closes the
anonymous database. It does not port any live engine calls from the
oracle.

The fixture regeneration verifies six exact Python source digests and
uses pinned AST definitions, not their implementation recreated by the
test. Gzip and temporary restore runner operations are recorded by inert
fakes. The tool-dependent custom/tar cases are refused in the fixture;
no archive binary runs. Reports include 30 verification vectors:
17 matching accept/refuse results and 13 intentional stricter refusals
(known prior checksum, declared stored/expanded and row counts, complete
single stream, exact COPY, restricted values/commands). On accepted
fixtures Go also checks the expected exact logical order and payload.
In four pinned temporary-restore recordings the fake validates isolation,
collision refusal, failed load behavior, and cleanup failure. They are
not proof of a real PostgreSQL restore.

```sh
pin=7dc982b8e1c8e5a472e2a0d538187e491637cc4e
for n in managers/database/backup_verify managers/database/psql_script managers/database/backups managers/database/base managers/database/backup_records managers/backup_destination_files; do
  git -C "$PINNED_REPO" show "$pin:src/noust/$n.py" > "$PRIVATE_DIR/${n##*/}.py" || exit 1
done
python3 -IB internal/dbbackupfixture/testdata/oracle.py "$PRIVATE_DIR" |
  cmp - internal/dbbackupfixture/testdata/cases.json
go test -race ./internal/dbbackupfixture ./cmd/noust-db-backup-fixture
```

Retention is a separate policy planner, not permission to ignore an
integrity failure: only scheduled dumps enter rotation, held copies
are excluded, and the newest as well as newest not-known-bad are kept.
This fixture has no collector, retention mutation, DB catalogue update
or backup file deletion. Existing Go static-app backup stages and
`dbplan` naming and ownership previews remain independent.
