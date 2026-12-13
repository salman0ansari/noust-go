# Explicit project and environment creation

This package only parses a request. It does not open a database, infer a
caller, check authority or publish changes. The private copy editor must
resolve selectors inside its own transaction and check the expected version.

The two supported argument shapes (after removing any editor options) are:

```text
project create NAME --team TEAM --slug SLUG
environment create NAME --team TEAM --project PROJECT --slug SLUG
```

Each named option is required once, in any order after NAME. All selectors
are ASCII, stripped of surrounding spaces and lowercased. A slug contains
1–40 letters, digits or internal hyphens. Names are 1–80 Unicode code points
after trimming, graphic only, with no leading hyphen. This is deliberately
narrower than the Python CLI: no default selectors, generated slugs, blank
name fallback or case-folding non-ASCII characters into identifiers.

## Test-only reference

`go test -race ./internal/projectshape` needs no Python process or database.
The parser tests compare normalized input, not the result of committing it.
A syntactically valid request can still have a missing parent or collision.

The independent reference is Noust `7dc982b8`, specifically
`src/noust/cli/commands/{project,environment}.py` and
`src/noust/core/teams/{model,repository}.py`. To replay the inert
`testdata/reference.json` without any live database:

1. Load `owners.sql` then `seed.sql` **once** in a fresh in-memory SQLite
   connection, foreign keys on, statement cache disabled. The DDL contains
   only the three owner tables from `schema_v14.TEAMS_SQL`. Do not instantiate
   the default store, CLI, audit logger or accounts subsystem.
2. Inject that connection into `TeamStore` via a fixture implementing
   `_get_connection` and the transaction context of `NoustStore._transaction`.
   Set the row factory to `sqlite3.Row`. For each successive case, set
   `repository.now` to return 1700001000.25 plus its zero-based index.
3. Pass the explicit name, selectors and `created_by="cli"` to
   `TeamStore.create_project` or `create_environment` in the order shown.
   Check returned IDs, parent IDs and normalized shape. Each new project
   must also have the `production` / `Production` environment with the same
   timestamp and creator. The initial team rows and previous rows stay intact.
4. Map `TeamConflictError`, `TeamNotFoundError` and `ValidationError` to
   `duplicate`, `missing` and `invalid`. For `rollback` only, have SQLite's
   test authorizer deny the environment insert after the project insert.
   Each refusal must leave all rows and `sqlite_sequence` unchanged. Remove
   that refusal for the following identical request.
5. Compare final IDs in `list_projects()` and `list_environments()` order:
   by team name, then project name, then environment name if applicable.
   The fixture avoids ties. No resource, role or membership rows are needed.
