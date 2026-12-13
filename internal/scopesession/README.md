# Synthetic scoped sessions

This package models session lifetime and revocation for one pre-identified
subject in a **closed test fixture**. It has no login, request handler,
cookie, bearer token parser, network access or production gate
integration. It neither authenticates the account nor decides if a real
operation can run.

The base store is memory-only. An optional [digest metadata adapter](../sessionstore/README.md)
exercises close/reopen in a separate synthetic lab. It cannot recover a token.

## Contract

Create a store for one [accesssnapshot](../accesssnapshot/README.md) request
and one permission: `apps.read`, `apps.operate` or `apps.deploy`. Neither an
account ID nor a requested permission proves a grant. The fixture must
validate the account and exact placement before issue, use and renewal.
Callers cannot pass in approvals, roles or custom validators.

- `Issue(ctx)` returns an opaque Go value for this store only. Its secret
  comes from 32 random bytes mixed with a non-wrapping issuance counter.
  The store retains only SHA-256 digests plus lifecycle metadata and its
  immutable binding. The public values redact ordinary formatting and JSON.
- `Use(ctx, token, binding)` requires the same identity, application or
  service, ownership chain, permission, fixture root and SHA-256. A valid
  request is not a reservation of rights: check again before the action.
- `Rotate(ctx, token, binding)` permits one successor from half the window
  onward. The original absolute deadline survives. Retired handles cannot
  be used, renewed or exchanged for their successors.
- `Revoke(token)` accepts even a retired digest to remove one entire
  family. `RevokeAll()` affects all families and pending operations **only
  in this store**, including copies sharing that state. It is not account-
  wide, cross-process or cross-store revocation.
- A store allows 1–256 families and at most eight rotations per family.
  Full capacity rejects new issue rather than displacing an active family.
  A ninth renewal ends that family. Expired records are removed lazily.
  Window and idle must be at least one minute and no longer than absolute;
  absolute is capped at 12 hours. There are no background goroutines.

Policy reads run outside the lock. On their return, the store rechecks
revocation generation, exact current digest, capacity, cancellation and
deadlines before changing state. A failed or changed fixture check clears
the binding's families. A clock rollback or missing time does likewise.
This assumes the caller controls the immutable fixture, not an adversarial
writer. For a new revision, revoke the old store and create a new one.

## Pinned comparison

The [trace](testdata/lifecycle.json) uses the pure timing and in-memory
session methods at Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`:
`src/noust/web/auth/tokens.py` (`_idle_expired`, `_note_activity`,
`_past_absolute_deadline`), `sessions.py` (`get`, `touch_activity`, `rotate`,
`revoke`) and `constants.py`. Start at second 0 with a 120-second window,
90-second idle limit and 240-second absolute limit. Each index denotes
the original family member (0) or the next successful renewal. The trace
driver applies the Python half-window rule, caps successor expiry at the
original absolute deadline, and uses only throwaway in-memory rows.

Across 29 steps in eight traces, 27 agree and two deliberately deny earlier:

- At the exact idle deadline, Go denies; Python denies *after* it.
- After rotation Go denies immediately; Python allows a 30-second overlap.

Both throttle activity updates to 30-second intervals. Python normally
recomputes rights after a role change. Here **any** change to the pinned
fixture closes the old binding rather than adopting new rights. No live
policy settings, IP binding, identity proof, account recovery, MFA, CSRF,
or elevation behavior is implemented. The concurrent tests use the real
synthetic SQLite reader and private test clocks/entropy; they need no
external service or Python interpreter.

```sh
go vet ./internal/scopesession
go test -race -shuffle=on -count=3 ./internal/scopesession
```
