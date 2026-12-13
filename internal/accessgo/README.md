# Account access decisions in Go

`internal/accessgo` evaluates **one already authenticated account** against
a trusted, consistent set of role and placement rows. It is a standalone
policy component. It does **not** authenticate anyone, authorize live
requests, or change the Go viewer. Never pass a user-supplied role, an
unverified claim, or a viewer backup into an authorization decision.

## Caller contract

Resolve the effective account status, current account roles, scoped bindings,
memberships and actual ownership chain on the trusted side for **this request**.
If any required read fails, deny the request. Do not reuse an old policy on
error. A missing resource is not an instance resource.

- `Compile(account, roles, hierarchy)` checks the account, role catalog,
  assignment shape and ancestry and returns an immutable decision object.
  An error returns a zero policy; all its checks deny.
- `Can(Scope{Kind: Environment, ID: id}, AppsRead)` checks the **actual**
  placement of the resource. Use its most specific scope, not a team or
  project selected by the caller. The parent chain comes from the hierarchy.
  `CanInstance` is only for genuinely instance-level requests.
- `VisibleProject` is a navigation hint, not a permission check. For an
  environment-only assignment, its parent can appear in a picker without
  granting access to the project, its siblings or its team.

The instance role set is a floor, not proof of visibility. An operator
outside a team has no access to its resources. Within a reachable placement
the policy unions the account's instance permissions with applicable team,
project and environment grants. A lower role on a child cannot remove a
parent permission. Only a team binding can add team management; no scoped
role can add machine permissions. Edited instance roles and team memberships
with the same name are independent.

## Limits

This component models existing assignments, not the rules for creating or
changing them. It does not cover credential or token handling, legacy
payloads, service and fleet principals, ownerless rows, role admission,
compliance controls, operation-specific checks or storage. Resolve
instance assignments into `Account.Roles` before compiling: raw legacy
instance-binding rows are not supported. A custom role with no applicable
scoped permissions, a missing role or a malformed binding fails closed,
rather than reproducing the legacy fallback to viewer or partial results.
There are no database calls, HTTP handlers, or new dependencies.

## Reference checks

```sh
go vet ./internal/accessgo
go test -race -shuffle=on -count=3 ./internal/accessgo
```

The [fixture](testdata/decisions.json) records outputs from the pure Noust
4.3 Python definitions at `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
No existing accounts, sessions, tokens or databases were used. The Go
tests do not run Python. They also compare the two bundled role catalogs
to the Go implementation; those JSON files are test inputs only.

To reproduce the expected decisions, use the assignments in each fixture
case and the synthetic topology and definitions in `fixtures()`:

1. Apply [RoleStore.permissions_for](../../src/noust/core/access/roles.py)
   to the shipped and synthetic role sets. Collect the scoped grants with
   [resolve_grants](../../src/noust/web/permissions/access.py) and calculate
   visibility with [TeamStore.scope_for](../../src/noust/core/teams/repository.py).
2. For each of teams 1–3, projects 1–4, and environments 1–5 (in that order),
   use [Scope.sees_placement](../../src/noust/core/teams/scope.py), then
   [permissions_at](../../src/noust/web/permissions/team_roles.py) if visible;
   otherwise expect the empty set. The payload's permission ceiling is
   the union of the account and scoped grants.
3. `Instance` and each entry in `Grants` index the deduplicated sorted
   permission lists in `Sets`. `Projects` records the four
   `Scope.sees_project` results. Compare every permission, including each
   denial, and each navigation result: 32 synthetic profiles ×
   (13 contexts × 34 permission names + 4 navigation checks) = 14,272
   decisions. Separate tests cover edits, revocations, invalid inputs
   and concurrent reads.
