# Owner and session storage lab

This is a **Go test**, not a setup command. The viewer keeps its own
authentication and in-memory sessions. Use an ordinary Linux account on
amd64 or arm64, Go 1.23 with CGO and the pinned SQLite driver.

```sh
go test -race -shuffle=on -count=3 ./internal/ownerschema ./internal/staticschema ./internal/scopesession ./internal/sessionstore
go test -race -count=1 -v -run '^TestOwnerSessionLab$' ./cmd/noust-go
```

## What the test compares

The [integration test](../cmd/noust-go/owner_session_linux_test.go)
opens two separate, fresh in-memory databases. Both reproduce the
default ownership chain and six **unassigned** role definitions at
Python commit `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. Neither
contains an account, grant or version stamp. The production environment
name is a label, not an active installation.

| Partial marker | Application tables | Coverage |
| --- | ---: | --- |
| [NOS1](../internal/ownerschema/README.md) | 11 of 183 | Ownership, roles and an empty ledger |
| [NSS1](../internal/staticschema/README.md) | 16 of 183 | The same 11 plus apps, sites, domains, releases and deployments |

The counts exclude SQLite's own sequence table. The second bootstrap
commits its owner stage first. A failed static stage may leave only
that partial state; discard the handle on any error. Neither bootstrap
adopts or exports a file. The [remaining 167 tables](../internal/staticschema/testdata/excluded.txt)
are not available in NSS1.

The test compares the six names, kinds, permission lists and edit flags
with an independent [synthetic policy fixture](../internal/accesssnapshot/testdata/profiles.sql),
then discards the memory databases. Only the fixture, pinned and opened
read-only, supplies the simulated account decisions. No roles or
identities are transferred between databases.

## What survives a reopen

The viewer and disabled fixtures cannot create an operator store.
The authorized fixture opens a separate private metadata directory.
Two test handles survive a close and reopen **in the caller's memory**.
The test refuses a stale revision, revokes one family while the other
remains usable, then revokes both. Each result is checked after reopening.
The policy fixture stays byte-identical.

The [metadata store](../internal/sessionstore/README.md) saves bounded
digest lineages and lifecycle metadata, not bearer values. Keep the
latest revision separately, including after a denial or reopen. Losing
that pin is not recoverable by trusting the stored bytes. There is no
login, raw-token import or cross-process session restoration. See the
[session lab](go-scoped-session.md) for expiry and authority boundaries.
