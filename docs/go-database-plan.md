# Review a PostgreSQL fixture from stdin

`noust-go database plan-local` compares **synthetic evidence**. It does not
read Noust state, connect to a database, open a dump, run SQL, install
software, change accounts or restore data. An accepted plan proves only
that the declarations passed the checks. The CLI has no apply mode.

## Run the two examples

[Build the native CLI](GO.md#build-and-verify), set `$bin` to that executable
and run from the repository root. The SHA-256 pins below include each
example's trailing LF. A changed byte fails closed. Use the checked-in
synthetic examples, never credentials or a production inventory.

**Provisioning review** for an existing non-static app, a declared running
PostgreSQL 17.2 and confirmed absence of its derived role and database:

```sh
"$bin" database plan-local - \
  --sha256 6221ac50a4e715133e84b17ddf42681ce3593933c0a8d5b69270249632548f1b \
  < cmd/noust-go/testdata/postgres-provision.json
```

Expect `synthetic: true`, `preview_only: true`, database
`worker_example_test_db` and six ordered labels under `would_write`.
The fixture author supplies the earlier observations. Nothing is created.

**Restore-copy review** for an independently declared, linked source.
The first candidate name is taken. The evidence describes a hypothetical
previous check, not an actual PostgreSQL dump or a successful restore.

```sh
"$bin" database plan-local - \
  --sha256 df2835d092200fd5be1ac6a772a04ab5c81abd9294b2eadd708cc712699fb23b \
  < cmd/noust-go/testdata/postgres-restore-copy.json
```

Expect `copy.name: "worker_example_test_db_restored_20240229_2"` with
`isolated` and `detached` both true. The three labels describe a new copy,
not replacement of the source. No name is reserved. Review again if
availability, capacity, verification or ownership evidence changes.

## Input contract

* The single input is a JSON document of at most 65,536 bytes. The
  lowercase digest covers every byte, including whitespace. Supply a pin
  for the exact document **after independent review**. A matching digest
  proves neither provenance nor the truth of any assertion.
* Follow the [provision](../cmd/noust-go/testdata/postgres-provision.json)
  or [restore-copy](../cmd/noust-go/testdata/postgres-restore-copy.json)
  shape. Keys are case-sensitive; their order does not matter. Tags,
  duplicate or unknown keys, missing evidence, nulls, malformed numbers
  and trailing documents are not accepted. The requested version may be
  omitted. Only `restore-copy` takes a `dump` evidence object.
* A bare lowercase ASCII `.test` domain and exact positive project,
  environment and application IDs identify the synthetic owner. The
  administrator flag is a declaration, **not authentication**. Explicit
  empty arrays mean confirmed absence, not unknown state. Supply at most
  one matching role, ledger row and database. The role label in a ledger
  row must match the derived identifier. No credential fields are accepted.
* The [decision rules](../internal/dbplan/README.md) specify version,
  ownership, proof and scratch requirements and the 99-candidate limit.
  The returned JSON omits the raw role, account material, owner tuple,
  evidence and occupancy lists. It includes the derived database name,
  the optional copy name, version, input digest and planned write labels.
* Exit 2 indicates command usage or malformed pins. Exit 1 indicates a
  digest mismatch, refused input, interruption or I/O failure. Do not
  use partial output. There is no listener, authentication or platform
  integration behind this command.

## Verification

```sh
go test -mod=readonly -race -count=1 -run '^TestDatabase' ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/dbplan
```

The [permission and manifest lab](go-postgres-review.md) is separate.
A fixture cannot become an account grant, live policy or deploy action.
