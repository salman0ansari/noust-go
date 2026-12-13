# Durable synthetic session metadata

This is a Linux persistence adapter for [scopesession](../scopesession/README.md),
**not a login system**. It uses an owner-created, marked synthetic SQLite
[access fixture](../accesssnapshot/README.md) and a separate private
metadata directory. It neither opens a Python session database nor changes
the viewer, CLI, gate or live account behavior. No service is started.

## What survives

The [adapter](../scopesession/durable_linux.go) restores digest lineages
into the existing private Go state, runs the ordinary issue, use, rotation
or revocation transition, and persists its result. There is no second
permission engine. Account, team, project, environment, app, service,
permission, fixture pin and limits are committed by one scope hash. The
identity, path, roles, clear token, IP and credential material are not
session metadata.

- Opening and using a binding re-check the pinned fixture. A failed policy
  check retires that binding's families. A changed fixture or limits cannot
  be substituted at reopen. Revocation via any retired handle removes the
  successor too. `RevokeAll` is local to this authority, not all accounts.
- The original absolute and idle deadlines survive close/reopen. Observing
  time on reopen advances the wall-clock floor, **not** user activity.
  Clock rollback denies access. Keep the host clock trustworthy; elapsed
  power-off time is only observable through that clock.
- An opaque token may stay in the synthetic caller's memory while its
  authority closes and reopens. A process restart can validate the metadata,
  not retrieve usable tokens: no parser, raw export, cookie or bearer import
  exists. There is no production authentication or session migration here.

## Caller contract

Use `scopesession.CreateDurable(ctx, dir, binding, limits)` on an empty
directory. Use the returned handle's `Issue`, `Use` and `Rotate` as with
the ordinary synthetic store. Check errors from `Revoke` and `RevokeAll`.
No success is returned for an uncertain commit. Close is not logout.

Retain the latest `Revision()` **independently of the directory**, including
after opens and denied operations: expiry, time observation, and policy
invalidation can all advance it. Coordinate this record with the single
owner. Pass that exact checkpoint to
`scopesession.OpenDurable(ctx, dir, binding, limits, expected)`. A wrong
or absent pin never initializes a new authority. A busy or stale writer
fails closed and must not guess a newer revision by reading the data file.

## Native format and failure behavior

`sessions.bin` uses native format **NSMD v1**, big-endian, with sequence,
scope digest, wall-clock high-water mark, serial, generation and family
count. Each family has original, issuance and activity times plus one to
nine SHA-256 digests (current last). The cap is 256 families, 96 KiB.
The decoder rejects unknown versions, malformed times or counts, duplicate
digests, incomplete and trailing data. There was no prior native durable
format. A Python store, v0, or future format is **not** silently adopted,
upgraded, repaired, or treated as empty.

The dedicated absolute 0700 directory and 0600 single-link files must be
owned by the effective user. Symlinks, unexpected entries, unsafe writable
ancestors and replacement files are refused. The revision commits to the
bytes and directory/file identity. Updates take a nonblocking exclusive
directory lock, compare the pinned generation, sync a pending intent before
the transition, write and sync the new bytes, check the old revision again,
atomically rename and sync the directory, then verify the published image.
An interruption can leave a pending intent or a newer generation without
a retained pin. **Do not fall back to the old grant**: abandon that run and
start empty in another private directory. The same applies if an open
rejects an invalidated active authority.

Assumes a local Linux filesystem honoring advisory locks, rename and fsync,
a cooperative private owner, no same-UID attacker, and a separately trusted
current revision. This cannot detect rollback of both the independent
checkpoint and the exact matching storage state. Tests exercise a simulated
interruption, not actual power loss or cross-host filesystems.

## Evidence

Pinned Python comparison: `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`,
`src/noust/web/auth/sessions.py` (get, rotate, revoke) and `tokens.py`
(verification and hard deadline). The adapter retains the existing
[synthetic lifecycle differences](../scopesession/README.md), particularly
no grace for a rotated predecessor and immediate denial at idle equality.

```sh
go vet ./internal/sessionstore ./internal/scopesession
go test -race -shuffle=on -count=3 ./internal/sessionstore ./internal/scopesession
```
