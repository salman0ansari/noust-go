# Read recorded restore drills for one domain

Use this when a recent attempt failed and you want to know which attempt
last had a saved success flag. It is a **history query**. No restore,
verification, archive access or scheduling action occurs.

## Use an offline copy

[Build the Linux CLI](GO.md#build-and-verify). As an ordinary user, set
`NOUST_DATA_DIR` to an **existing, verified, standalone, closed** v18
SQLite copy. Never point it at an active installation. The rules for a
[private service inventory](go-recorded-services.md#run-it) also apply here:
owner-private 0700 directories, one 0400 or 0600 regular
`state/noust.db` file with no links to it elsewhere, no symlink components
or SQLite sidecars, and no writers during the read.

Only use a copy you are authorized to read **in full**. The current
application must have a valid team, project and environment chain. This is
not tenant authorization. The drill table is keyed by domain, not app ID;
renamed or reused names can include **another owner's** attempts. App
creation times can be local timestamps without offsets. There is no safe
conversion to a historical ownership cutoff. Keep the results private.

```sh
# Substitute the private directory and bare primary domain in your copy.
export NOUST_DATA_DIR=/absolute/path/to/private-copy
"$bin" backup drills app.example.test
"$bin" backup drills app.example.test --limit 1 --json
```

One domain is required. There is no all-applications fallback. ASCII case
is normalized; use the primary name, not an alias, wildcard, URL or IP.
`--limit` is a decimal integer from 1 through 100 (default 10).
`--json` can also precede `backup`.

## Interpret the result

On the [synthetic fixture](../internal/state/testdata/drills.sql), only
attempt 5 fits the second command's page. It failed. Attempt 4 is the
highest ID with a saved success, even though attempt 1 has a later clock
reading. An earlier success says nothing about a newer backup.

```json
{
  "domain": "app.example.test",
  "historical_ownership_verified": false,
  "items": [{
    "id": 5,
    "domain": "app.example.test",
    "trigger": "manual",
    "recorded_ok": false,
    "started_at": "2026-01-03T03:01:00+00:00",
    "finished_at": "2026-01-03T03:01:01+00:00",
    "duration_seconds": 1
  }],
  "last_ok_at": "2026-01-03T03:00:05+00:00",
  "last_ok_id": 4,
  "scope": "domain_history",
  "snapshot": true
}
```

- Newest ID first. `last_ok_id` and its corresponding finish time
  `last_ok_at` cover **all** selected-domain records, not just this page.
  Both are null if none succeeded. An empty `items` means no saved attempts.
- The result uses the recorded `ok` bit, like the upstream latest-success
  selection, not a new verdict computed from private step descriptions.
  No backup name, report text, database name, step detail or schedule
  is selected. The trigger is only the recorded `manual` or `schedule` label.
- Both timestamps must be UTC with seconds and an explicit `+00:00`.
  A clock moving backwards yields duration zero, not a change in ordering.
  More than 2,048 matching rows or any invalid required metadata, even on
  an older row outside the page, refuses the whole report.
- Exit 0 means the **query** succeeded, including an empty history or a
  failed most recent drill. Missing or malformed data, invalid domain and
  output errors give exit 1; invalid usage gives 2. No restore-drill HTTP
  route, live "Run" action or new permission is enabled.

## Check it without an installation

```sh
go test -mod=readonly -race -count=1 -run 'Drill' ./internal/state ./internal/cli ./cmd/noust-go
```

The tests combine [snapshot.sql](../internal/state/testdata/snapshot.sql)
with the drill fixture in a temporary directory. They check the exact JSON
keys, private file controls, output failures, hidden identifiers, bounds,
and a success outside the page. [Store comparison notes](../internal/state/DRILLS.md)
explain the differences from Noust's full Python report.
