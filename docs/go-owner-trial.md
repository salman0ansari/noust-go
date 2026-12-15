# Try a project and static app on a fresh database

Use this to check which environment owns an app, without importing a
database or creating a server. [Build the Go CLI](GO.md#build-and-verify)
with CGO enabled. Neither command needs files from your app.

```sh
"$bin" snapshot trial --team default --project shop \
  --environment staging --domain shop.example.test

"$bin" snapshot trial --team default --project shop \
  --environment production --domain shop.example.test
```

Both commands succeed even though the project and domain are the same.
**Every invocation starts from scratch.** The command first verifies
the complete [fresh 4.3.0 schema and seeds](go-fresh-schema.md). It
uses no input file, data directory, session, existing database or network.
The receipt is JSON, not a saved resource or a permission grant.

## Read the first result

```json
{
  "operation": "trial",
  "synthetic": true,
  "in_memory_only": true,
  "persisted": false,
  "schema_version": 18,
  "application_tables": 183,
  "record": {
    "team_id": 1,
    "project_id": 2,
    "production_id": 2,
    "environment_id": 3,
    "app_id": 1,
    "primary_id": 1,
    "additional_environment": true,
    "primary_enabled": true,
    "ssl_enabled": false,
    "deployed": false,
    "app_type": "static",
    "stored_status": "unknown"
  }
}
```

The project includes a Production label (ID 2). The first request adds
staging (ID 3) and registers the app there. The second selects Production
instead: `environment_id` equals `production_id` and
`additional_environment` is false. These are IDs inside each separate
simulation, never IDs to use on an installation. The receipt omits the
input names and timestamps. Different requests can yield identical IDs.

`primary_enabled` describes a row in `domains`. It does **not** mean
anything is reachable. No DNS record, certificate, port, service, web
server or deployment is created. Both `deployed` and `ssl_enabled` are
false. The command neither reads credentials nor creates an account,
membership or grant.

## Inputs and refusals

Pass exactly one separate value for each of the four flags, in any
order. Use lowercase ASCII letters, digits and internal hyphens only.
No whitespace, case conversion, URLs, paths or wildcard domains.

- `--team` must explicitly name the seeded team, `default`.
- `--project` must name a **new** project, not the seeded `default`.
  Project and environment slugs are 1–40 characters.
- `--environment` selects `production` or adds one new label.
- `--domain` is a bare synthetic name ending in `.test`, with one or
  more labels before that suffix, up to 63 characters per label and
  253 characters in all.

Exit 0 returns the complete receipt. Exit 2 means malformed arguments.
Exit 1 means a refusal (including a missing team or duplicate project),
unavailable driver, interrupted check or failed report. No failure
authorizes further work. Nothing persists, including after an output
error. To keep metadata between invocations, use the **separate**,
reduced [static demo](go-static-app-demo.md), not a trial ID.

## What the database actually does

1. One transaction creates and verifies all 183 application tables and
   the canonical seeds on a private SQLite memory connection.
2. A second transaction inserts the project and its Production environment
   with the same timestamp, optionally inserts the additional environment,
   resolves the exact numeric owner chain, and inserts both the static app
   and its primary name. A joined read checks the result before commit,
   along with the structure, foreign keys and absence of grants.
3. Registration errors roll back the **entire second transaction**.
   The connection and its database are discarded before any success
   receipt is returned. No database handle or serialized copy is exposed.

The [pinned Python reference](../internal/freshschema/testdata/trial/README.md)
uses the original TeamStore and NoustStore operations. The Go trial
intentionally combines their registration writes into one transaction.
This checks database behavior, not authentication, migration, deployment
or end-to-end parity with the Python console.

```sh
go test -mod=readonly -race -count=1 -run '^TestTrial' ./internal/freshschema ./cmd/noust-go
```
