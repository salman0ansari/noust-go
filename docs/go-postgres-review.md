# Review a PostgreSQL change for one application

This conformance test follows an existing **non-static application** through
manifest comparison, scoped permission decisions, a PostgreSQL provisioning
preview and an isolated restore-copy preview. It uses in-memory facts only.
It does not connect to an engine, issue SQL, read a dump, provision a
database or expose a new endpoint.

## Reproduce

From the source root with the [Go build prerequisites](GO.md#build-and-verify):

```sh
go test -mod=readonly -race -count=1 -v -run '^TestDatabaseReview$' ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/dbplan
```

The [test](../cmd/noust-go/database_review_test.go) provides a Python-type
application, `worker.example.test`, in synthetic project 11 and environment
111. It checks:

1. JSON and YAML produce the same single `app.database` intent for the
   existing application. The test supplies the typed engine and scope
   independently. No request is derived from a free-form action summary.
2. A fixture role has read, write and manage permissions for this environment
   only. A viewer, another environment, another team and a mismatched app
   fail the lab check. This check is deliberately stricter than a read-only
   API. It does not authenticate an operator, prove administrator status,
   or authorize a real change.
3. An explicit, complete empty inventory and a declared running PostgreSQL
   17.2 satisfy the requested major 17. The plan identifies a role and
   database, names the variable `DATABASE_URL` without a value, and lists
   six ordered intents. Independent administrator evidence is required.
4. A second fixture supplies matching role, database and ledger records.
   The manifest no longer requests a database. Rechecking the provisioner
   keeps only the grant intent; it does not plan duplicate creation.
5. The copy preview checks supplied evidence about a hypothetical verified
   and previously restore-tested dump. The first candidate is occupied,
   so the result names a detached `_2` copy in the same scope. Marking
   that candidate occupied yields `_3` on the next review. Missing digest
   evidence, insufficient scratch space and changed scope are refused.

## What is and is not equivalent

The [library and fixture provenance](../internal/dbplan/README.md) document
the pinned Noust 4.3 implementation and bounds. The test input sets are
declarations, not discoveries about a running server. Certain inconsistent
or ambiguously owned states that upstream would tolerate are refused.
The plan cannot verify the contents of a real dump, hold a name, issue
a credential, apply an environment change or run a restore.

This integration does **not** establish parity for the database API, the
installation wizard, remote engines, other database types, live telemetry,
backup storage or execution. The [cutover gate](go-cutover.md) still counts
these gaps.
