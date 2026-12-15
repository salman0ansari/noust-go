# PostgreSQL change previews

`dbplan` calculates a **review-only** sequence of changes for one synthetic
application. It never connects to a database, reads a dump, touches a host,
generates credentials, or accepts query text or commands. No API route or
executor is attached. This is not a full port of the database wizard.

## Inputs and decisions

- `PreviewProvision(Request, Inventory)` derives the database and login
  role from a canonical lowercase ASCII `.test` domain. The engine must
  already be running. A requested `17` matches `17.2`; `17.2` does not
  match `17.21`. The plan names the default environment variable, not a
  value or an environment edit.
- `PreviewRestoreCopy(Request, Inventory, Dump)` requires an intact, linked
  source. It plans a **new**, isolated copy and a detached ledger record in
  the same project and environment. The source username is tracking
  metadata, not a new grant. The failure flag describes upstream cleanup
  intent for the fresh copy only, not a guarantee of cleanup.
- Errors return an empty plan and a fixed error, not supplied strings or
  partial changes.

The caller must already be a trusted administrator. The administrator and
completeness flags are fixture declarations, not security checks on clients.
Match the owner tuple (project, environment, application) and domain against
independently established facts. Both the role scope and its recorded owner
matter: `shop.example.test` and `shop-example.test` derive the same names.
Positive IDs must be exact JSON integers through 2⁵³−1; an unlinked ledger
row alone may have application ID zero.

Supply the full projection for the **derived** pair: explicitly empty slices
for confirmed absence, otherwise one row each for the role, ledger record
and database. Include material and owner-marker presence even for a staged
role that does not yet exist. Check role links across the entire engine.
Never turn an unavailable observation into an empty slice. A restore's
`Occupied` must include every claimed name in the candidate family from
both the engine and ledger, even if claimed by someone else.

## Python reference and deliberate restrictions

Pinned reference: Noust `7dc982b8` under `src/noust/`.

- `core/utils.py`, `deployers/helpers/databases.py` and
  `managers/database/{choice,service}.py`: collapse separators, hash the
  original dash-form application name on truncation and fit each identifier
  to 63 bytes. Match versions by numeric components. Stage role material and
  ownership, record the database, create the role before its database,
  then grant. A retry skips existing resources. A linked legacy role can
  acquire a missing owner marker; a detached record needs an exact marker.
- Narrower than Python: no engine installation or aliases, unnormalized
  input, custom names, elevated or `pg_` roles, foreign links, stale markers,
  uncertain material, or mismatched engine owners. A crash before ownership
  was recorded needs reconciliation, not a guess. No automatic owner repair.
- `managers/database/{backups,service,base}.py`: try the timestamped name
  `<base>_restored_YYYYMMDD`, then suffixes `_2` through `_99`, shortening
  the base for each. Do not use the runtime clock or a random fallback.
  Reject exhausted, incomplete, duplicate or unrelated candidate evidence.
  No replacement, privileged restore or loading into an existing database.
- Local copy policy requires an exact engine version, real calendar stamp,
  successful verification and previous restore test, matching recorded and
  observed byte counts and nonzero SHA-256 digests. Apply the upload default
  from `uploads.py` (10 GiB) and expansion cap from `imports.py` (256 GiB)
  as hard limits for all fixtures. Require an expanded size at least as large
  as the dump and **more than** 64 MiB of scratch space left afterward.
  These are conservative preview rules, not universal PostgreSQL limits.

This package only compares evidence; it cannot inspect actual contents. A
plan is **not a dump integrity seal, name reservation or authorization**.
Any later adapter must recheck scope, ownership, target availability,
version, dump integrity, capacity and isolation independently before acting.

## Checks

Run `go test -race ./internal/dbplan`. The [pinned vectors](testdata/postgres.json)
were obtained from `DatabaseService.plan_for_app` and
`DatabaseBackups.suggest_name` with inert managers and no connection URL.
Each case is domain, database, username, first copy, second copy, for the
synthetic stamp `20240229_235959`. The tests also cover interrupted
provisioning, scope changes, malformed data, size boundaries and all 99
deterministic copy names. No live engine or restore was tested.
