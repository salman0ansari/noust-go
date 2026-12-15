# Recorded restore drills for a domain

`Store.ListRecordedDrills(ctx, "app.example.test", 10)` reads one domain's
history from a **closed, operator-authorized whole snapshot**. It neither
runs a drill nor accesses any archive. A historical success cannot tell us
whether today's application or data can be restored.

## Scope and time

- Follow the existing `state.Open` contract: a trusted, private, standalone
  v18 SQLite copy with no writer, replacement or sidecars. The caller must
  check file ownership and control the directory. This is not a tenant API.
- Require one explicit bare domain under `NormalizeDomainOwner`. Resolve
  one unambiguous, canonical application, a project in an existing team and
  an environment in that same project. Reject missing or crossed links.
  Do not expand aliases or fall back to an unfiltered query.
- The current placement is only an inventory check. `restore_drills` has
  **app_domain, not app_id**. Exact domain records can survive deletion and
  reuse by another project, team or application. The Python fixture rejects
  a duplicate registration, then deletes and re-registers the name in
  memory. The new app has a different ID but sees the same domain history.
  Go also rejects ambiguous current owners, including a second application
  differing only in case.
- Do not estimate a registration cutoff. In Noust 4.3.0, `create_app`
  writes local `datetime.now().isoformat()` without an offset. Primary domain
  dates can be migrated from those values or preserved across a rename.
  Drill dates are UTC. No viewer-local timezone or clock is consulted.

## Output and refusals

Items follow `DrillRecords.list`: **descending integer ID**, not time.
The caller supplies a limit of 1–100 (CLI default 10). Validate the entire
selected domain before returning any page; refuse more than 2,048 matching
records. `last_ok_id` is the highest ID with saved `ok = 1`, even outside the
page, and `last_ok_at` is that record's finish time, as in
`DrillRecords.last_good`. Both are null without a saved success. No records
is a valid empty `items` array, not a missing table.

Each item has only `id`, `domain`, `trigger`, `recorded_ok`, `started_at`,
`finished_at` and `duration_seconds`. Only positive JSON-safe IDs, the
`manual` and `schedule` labels, integer flags 0 or 1 and real UTC timestamps
in the manager's `YYYY-MM-DDTHH:MM:SS+00:00` format are accepted. Elapsed
seconds follow `DrillReport.duration_seconds`, clamping negative clock
differences to zero. Invalid or missing dates do not stand for zero.

This is intentionally narrower than Python's `backup drills --json`.
Python recomputes its `ok` from the saved private steps. The Go reader
uses **only the stored flag**, which can disagree with the steps in a
damaged copy. It never selects `report` or `backup_id`, shows no summary
or step details, and does not look up the schedule or `drill_days`.
Invalid input returns `ErrInvalidFilter`; missing application `ErrNotFound`;
missing or computed required columns `ErrSchema`; bad placement, malformed
selected data or exceeded history bound `ErrRead`. No partial result,
untrusted values or paths accompany failures.

## Reproducing the comparison

The test-only oracle uses Noust Python
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, in particular
`src/noust/{cli/commands/backup_drill,core/restore_drills,core/store}.py`.
From the repository root with those sources and Python dependencies:

```sh
( set -eu
  d=internal/state/testdata
  actual=$(python -IB "$d/drills.py" src)
  printf '%s\n' "$actual" | cmp - "$d/drills.json"
)
go test -race ./internal/state -run '^TestRecordedDrills'
```

The oracle exercises the read-only command callback against synthetic
`DrillRecords.save` data in a fresh in-memory store, not CLI startup, a
schedule or a host. It substitutes a sentinel for the schedule lookup and
compares only the allowed projection. Durations and the last success
come from the upstream model and reader, not the command's JSON. The Go
tests use `testdata/drills.sql` on the fresh schema and on small malformed
copies, close setup handles and open 0400 files. A SQLite authorizer denies
private columns. The SQL overlay's opaque canaries deliberately differ
from Python's synthetic steps: never parse either to fill in missing flags.
