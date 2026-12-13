# Recorded services in a closed snapshot

`Store.ListRecordedServices(ctx, ServiceFilter{Domain: "app.example.test"})`
returns only `name`, `enabled` and `status` for one recorded application.
The label is the **saved** value (`active`, `inactive` or `failed`).
It is not a health check, permission check or claim that a unit is installed.
The enabled flag can disagree with the status. An enabled, inactive record
and a disabled, active record are both valid.

Use the existing read-only `state.Open` contract: a trusted operator's own
private, closed v18 SQLite copy, with no writers, sidecars or replacement for
the lifetime of the handle. The caller controls the directory and verifies
file ownership. No service reader opens a second database or a unit file.

## Scope and failures

- A domain is mandatory, with `NormalizeDomainOwner` input rules. No global
  list, wildcard, alias expansion or guess from a service name. The stored
  domain must be canonical and unambiguous. Require one positive integer
  application ID, a project in an existing team, and an environment in that
  same project. Resolve only by numeric links, not team or project slugs.
- Include only rows linked by `services.app_id`. The upstream schema permits
  unlinked records, including some created by ServiceManager. These have no
  provable application owner and are **not** selected. An empty list means no
  matching linked records, not that there are no running services.
- Check the selected app **before** filtering: at most 2,048 rows, exact 0/1
  flags, supported saved statuses, bounded ISO creation timestamps (also
  accepting the SQL default's space separator), and valid service identifiers
  of at most 64 ASCII bytes. Preserve spelling, but refuse duplicate names,
  including conflicting `unit` and `unit.service` records. Never read service
  commands, environment values, users, groups, ports, directories or unit files.
- Empty status and nil enabled omit the respective filters. Unknown app:
  `ErrNotFound`. Invalid input: `ErrInvalidFilter`. Incomplete or computed
  projection: `ErrSchema`. Invalid ownership, ambiguous unit or invalid/oversize
  selected inventory: `ErrRead`. No partial results or cell values on failure.
  A valid empty result is `[]`.

## Reference and verification

Noust Python `7dc982b8`, `src/noust/core/store.py` (`Service`,
`NoustStore.list_services`): match exact stored status and enabled equality
and descending **text** order of `created_at`. Go explicitly orders ties by
ascending ID; Python does not specify a tiebreaker. Validate names against
`validators/names.py`, with the ownership convention of
`ServiceManager._stored_service_names`. The stricter app placement, bounds
and refusals are local to this reader. This is **not** the live
`cli/commands/service.py:_list` projection: no systemd discovery, state
translation, timer phase, ownership probes, tags, logs or unit actions.

Run `go test -race ./internal/state -run '^TestRecordedServices'`. The
independent synthetic fixture overlays `testdata/service_inventory.sql` on
`testdata/snapshot.sql`. Its service table reproduces the Python DDL.
The tests include a SQLite authorizer forbidding private service cells,
cross-team and cross-environment cases, malformed rows outside a requested
status filter, concurrent callers, exact limits and unchanged file bytes.

For a differential check, use **only** disposable synthetic copies. For each
validated application, call the pinned Python store's `list_services` for
all 12 pairs of status (None, active, inactive, failed) and enabled (None,
True, False). Keep records whose app_id equals that app's ID and compare
`{name: row.name, enabled: bool(row.enabled), status: row.status}` in order.
Do not call the live CLI or service manager as a substitute oracle.
