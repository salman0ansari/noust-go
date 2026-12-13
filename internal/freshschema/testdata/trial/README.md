# Fresh static registration reference

[reference.json](reference.json) is a test projection of the Python store
at Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e` (4.3.0). It is not a
runtime dependency, a mock database or a trial against an existing server.

## Reproduce

Use a trusted, unmodified checkout of the pinned Python package and a Python
environment with its dependencies. Reference run: CPython 3.12.16 and SQLite
3.53.1. From the repository root, with `src` pointing at the same upstream
Python modules:

```sh
(
  set -eu
  d=internal/freshschema/testdata/trial
  actual=$(python -IB "$d/generate.py" src)
  printf '%s\n' "$actual" | cmp - "$d/reference.json"
)
```

The generator checks the sorted set of 1,687 Python source files under
`src/noust` by SHA-256 before importing Noust. For each file in Python
`Path` order the hash consumes its path relative to `src` in UTF-8, one
zero byte, and its raw SHA-256 digest. Use isolated mode and disable
bytecode writes as shown. The generator rejects optimized Python, disk
SQLite connections, file writes through Python's open calls, sockets and
child processes. These checks are not a sandbox for untrusted code.

## What the comparison covers

Each case starts from a **separate** SQLite `:memory:` connection with
foreign keys on, no pre-existing catalogue, and no file-backed store.
Only the filesystem constructor and connection lookup are replaced.
`NoustStore._create_fresh_schema` runs with its own DDL transaction,
the actual backfills and version 18 stamp. The catalogue must match the
[full schema fingerprint](../fresh.json). The seed clock is 1740000000.125;
SQLite's independent version timestamp is outside this projection.

* `TeamStore.create_project` receives an explicit team and uses the project
  slug as the name. Its production environment has display name
  `Production`. For other requests, `create_environment` adds exactly one
  more environment named with its slug. No account is involved.
* `resolve_target` uses the explicit three labels and an all-visible test
  scope. The target is cross-checked against the parent records, then bound
  with `ownership_target` for `NoustStore.create_app`. The static app has no
  source, deployment or TLS and its primary domain must actually exist.
* The generator verifies all non-NULL app values, the primary row, assigned
  IDs, sequence state, original hierarchy, and exact Python timestamps:
  `2026-01-02T03:04:05.123456` for the app and `2026-01-02T03:04:05+00:00`
  for the primary. Successful fresh runs have 14 or 15 total row changes
  including the 10 bootstrap changes. The 12-field JSON record intentionally
  excludes clocks, names and filesystem values. It compares stored status,
  not a live health check. Missing team and duplicate seed project have no
  record; their outcome labels describe Python exceptions, not Go diagnostics.

Two additional isolated stores exercise assertions **outside** the JSON:

1. Deny the environment insert, then the primary insert in a separate
   operation. Each first insert ran, but the failed pair leaves its rows
   and sequences unchanged. A retry receives the original IDs.
2. Use matching project and environment slugs across two synthetic teams.
   Verify missing and hidden targets, wrong project/environment pair,
   duplicate project, environment and cross-team domain, and invalid slug
   and server name refusals. The wrong pair is rejected by the actual
   ownership trigger. All connections pass foreign key and integrity checks.

Python can resolve implicit defaults, manage multiple teams and normalize
a broader set of server names. This trial requires explicit selectors, a
new project in the fresh seed hierarchy and a canonical synthetic `.test`
name. Python commits project + production, optional environment, then app
+ primary as separate API operations. A single all-or-nothing native trial
is a stronger guarantee; Python does **not** supply that cross-call rollback.
The comparison proves neither authorization nor production persistence,
migration, DNS, deployment, HTTP or command-line parity.
