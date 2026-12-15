# Rehearse a same-team app move and its undo

**Which records follow an app when it changes environments?** Build the
[Go CLI](GO.md#build-and-verify) with CGO enabled and try both destinations:

```sh
"$bin" snapshot move-trial shop.example.test --team default --project shop --env production
"$bin" snapshot move-trial shop.example.test --team default --project default --env production
```

Every command starts with its **own** fresh [Noust v18 schema](go-fresh-schema.md)
in memory. The fictional source is always `default/shop/staging`. The first
command keeps the project and changes only the environment. The second
changes both. Each command moves the app, reads back its new ownership,
then moves it back and verifies the original rows. Neither command reads
a snapshot, creates a file, starts a service or makes a network request.

## Read the result

Here is the second command's JSON with whitespace added:

```json
{
  "operation": "move-trial",
  "synthetic": true,
  "in_memory_only": true,
  "persisted": false,
  "schema_version": 18,
  "application_tables": 183,
  "record": {
    "from": {"team_id": 1, "project_id": 2, "environment_id": 3},
    "to": {"team_id": 1, "project_id": 1, "environment_id": 1},
    "moved": {"apps": 2, "sites": 2, "databases": 2, "backup_schedules": 2},
    "undone": {"apps": 2, "sites": 2, "databases": 2, "backup_schedules": 2},
    "restored": true
  }
}
```

The IDs belong to this simulation only. For the first command, the
destination IDs are `1/2/2`. Both commands change **eight rows** each way:

- The app and its direct preview change project and environment IDs.
- Each has one linked site and one database, matched by application ID.
- Each has one backup schedule, matched by the app's **primary domain**.

The preview's own child does not follow recursively. The unrelated app,
its linked records, and a schedule keyed by an alias all stay put.
Names, settings, timestamps and account permissions are not changed.
A database row moving here does not copy any underlying database. An
environment named `production` is a label, not a deployment target.

## What “restored” means

After fixture setup the forward move updates the four tables within one
SQLite transaction. The reverse move is a **second**, independently
checked transaction, not a rollback of an uncommitted change. The trial
reports success only after checking the moved rows and the return to the
starting data. On an error the current transaction is rolled back where
possible and the entire private database is discarded. An interrupted
command cannot change an operator's workspace.

The [reference cases](../internal/freshschema/testdata/move/README.md)
are based on the pinned Python `TeamStore.move_app_to`. These narrower
checks do not implement the live CLI or web operation. There are no
accounts, grants, audit events, scheduler changes, or host actions. In
particular, the trial does **not** check whether anyone is authorized to
manage either placement. It cannot take a file, connection or account.

## Inputs and failures

Use the bare fictional domain and all three separate flag-value pairs
shown above, once each, in any order. There is no implicit destination,
cross-team move, alias lookup, or same-placement success.

- Exit 0: the JSON receipt, or help with `snapshot move-trial --help`.
- Exit 2: malformed arguments, missing selectors or extra flags.
- Exit 1: unavailable or inconsistent trial, unknown placement, cancellation,
  or output failure. Do not interpret partial output as success.

This trial is independent of [snapshot trial](go-owner-trial.md). Neither
command uses `NOUST_DATA_DIR`, saves a database, or accepts IDs from a previous run.
