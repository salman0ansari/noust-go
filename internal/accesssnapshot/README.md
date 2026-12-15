# Scoped access fixture reader

`accesssnapshot` checks **synthetic policy facts**. It does not authenticate
a caller, authorize a live action, open a running store, or change a role.
There is no CLI, web handler, worker, production data import or gate change.

## Test caller

1. In a private absolute directory (0700), create `access-fixture.db` (0600).
   Execute [schema](testdata/schema.sql), [seeds](testdata/seeds.sql), then
   [profiles](testdata/profiles.sql) with SQLite in rollback-journal mode.
   Close the writer. Record the file's SHA-256 separately and keep the file
   unchanged (0400 or 0600). No credentials or live identities are needed.
2. Construct the expected numeric IDs from the test scenario, **not** a
   caller's role claims. For example, given the directory and recorded pin:

```go
r := accesssnapshot.Request{
    Root: dir, SHA256: pin, AccountID: 102,
    Kind: accesssnapshot.Application, TeamID: 1, ProjectID: 11,
    EnvironmentID: 111, AppID: 1001, Domain: "static.example.test",
}
s, err := accesssnapshot.Load(ctx, r)
if err != nil || !s.Can(r, accessgo.AppsDeploy) {
    // No permission at this exact placement.
}
```

3. The static application has no service. Account 102 has an operator grant
   only in environment 111. Account 101 can read but not deploy; 103 is
   disabled and cannot load. `Can` requires the entire original request,
   including the digest. Re-load for each new fixture generation. The result
   cannot detect later revocations or authenticate a supplied checksum.

A project request specifies just account, team and project. Application
requests add the exact app ID, lowercase `.test` domain and environment ID
(zero **only** for SQL NULL). Service requests additionally require the
service ID and exact service name. The reader verifies service → app →
project → team and checks the environment belongs to the same project.
The checked placement, not a caller-selected parent, goes to
[`accessgo`](../accessgo/README.md). Project navigation is not a grant.

## Input and limits

- Linux, cgo, bundled SQLite with deserialization. Other platforms and
  unsupported builds fail closed. No path discovery. The reader rejects
  symbolic links, hard-linked files, unsafe ownership or permissions,
  SQLite sidecars, WAL headers and missing fixture markers. The owner
  must keep the directory private and free of concurrent writers.
- The 8 MiB limit and explicit SHA-256 apply to the file as stored, not
  a reconstructed DB. Only verified bytes enter one private in-memory
  connection with query-only mode, trusted schema disabled, integrity and
  foreign-key checks. After schema validation, only named policy and
  placement columns are readable. No usernames, authentication material,
  service commands or application settings are selected.
- A projection above 8,192 rows, a malformed catalog, unknown role,
  missing account roles, residual lock, locked/disabled/invited status,
  stale binding, malformed ownership or schema change gives an error
  and a zero decision. This intentionally does not use Python's legacy
  `accounts.role` fallback or time-based unlocking. A valid but unrelated
  account gets no permission at this placement. This is not role admission,
  operation validation, proof of origin or full server compatibility.

## Compatibility evidence

Noust 4.3 source: `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. The fixture
uses eleven table declarations from `src/noust/core/store.py`,
`schema_v12.py`, `schema_v14.py` and `schema_v16.py`, plus the v13 and v14
additions to apps and accounts. Only the selected table definitions, not
a full installation, are included. The fixture uses application ID
`NA43` and Noust migration version 18. Its DDL fingerprint is SHA-256 of
the NUL-terminated type, name and SQL for each non-`sqlite_*` entry in
`main.sqlite_schema`, ordered by binary name. This deliberately rejects
even equivalent DDL reformattings. Seed permission lists come from the
bundled [reference catalog](../panel/permissions.json).

[Reference decisions](testdata/reference.json) were produced by applying
the pinned Python `effective_status`, `RoleStore.roles_of`, `permission_map`,
`permissions_for`, `TeamStore.memberships_of`, `scope_for`,
`AccessStore.grants_of` and `project_of_environment` methods to these
SQLite rows. For each active account, use `resolve_grants` and
`Scope.sees_placement` before `permissions_at`. Each case's `Sets` indexes
`Permissions` in target order. The Go test compares every allow and deny:
four active profiles × eleven targets × 34 names = **1,496 checks**.
The tests run offline and need no Python interpreter.

```sh
go vet ./internal/accesssnapshot
go test -race -count=3 -shuffle=on ./internal/accesssnapshot
```
