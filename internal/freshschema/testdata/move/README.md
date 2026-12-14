# Reference: move an application and its direct dependents

`reference.json` is a test oracle, not an instruction to move a live app.
The generator uses Noust 4.3.0, commit
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. It runs the actual
`TeamStore.move_app_to` and `move_app` in
`src/noust/core/teams/repository.py`, shared by the Python CLI and API.
It does not call the CLI, a web service, a deployment manager or a shell.
The Go application does not need Python or execute this file.

## Repeat the comparison

From the repository root with the pinned Python sources and their dependencies:

```sh
( set -eu
  d=internal/freshschema/testdata/move
  actual=$(python -IB "$d/generate.py" src)
  printf '%s\n' "$actual" | cmp - "$d/reference.json"
)
```

Use an ordinary isolated development environment, no installed server or
user data. The generator checks the Python module-set digest and the ordered
fresh SQLite catalogue digest before using the reference. It substitutes
a memory connection and fixed clocks, not the ownership or move logic.
Every case starts from a fresh v18 schema with foreign keys and the original
ownership triggers enabled. No accounts, memberships, role grants or real
caller are created. A `daily` schedule is only an inert metadata row.

## What should move

The source is `default/shop/staging` (team/project/environment 1/2/3).
Each app has a primary domain, one differently named site, one SQLite
database record and a schedule for its exact domain. The site and database
follow the app's numeric ID. The schedule follows the literal domain.

| App ID | Domain | Link | Expected effect |
| --- | --- | --- | --- |
| 1 | shop.example.test | Chosen application | Move |
| 2 | preview.example.test | Direct preview of 1 | Move |
| 3 | other.example.test | Unrelated (1/1/1) | Unchanged |
| 4 | child.example.test | Preview of 2 | Unchanged |

The fifth domain is an alias of 1, `alias.example.test`. Its own schedule
stays at 1/2/3. The fixture tests the direct-child predicate only. It does
not claim recursive movement or a rule for moving a preview's parent.

Two independent cases move to `default/shop/production` (1/2/2) or
`default/default/production` (1/1/1), then explicitly move back. Each leg
updates two rows apiece in `apps`, `sites`, `databases` and `backup_schedules`.
The oracle checks joined placement of all rows and compares every column
in those tables plus domains, teams, projects, environments and sequences.
Only project and environment IDs may change, not timestamps or status.
`restored` means equality of those logical records after a **second move**.
It does not promise filesystem rollback, crash durability or recovery of
application data. Four other cases independently refuse an absent
application, team, project or environment without writes.

## Checks outside the golden cases

The generator separately checks a hidden source, a denied destination
callback and an environment outside its project. It injects a SQLite
refusal at each of the four updates, both moving out and coming back.
Even after 2, 4 or 6 earlier row changes, the failed leg must leave the
previous state intact. It then retries and verifies the recovered state.

These are store checks, not authentication or authorization parity. Successful
cases use `Scope.everything()` with explicit selectors in one team. A narrow
Go trial can reject omitted selectors, no-op moves, cross-team destinations,
ambiguous ownership, unexpected followers or inconsistent cascades. Those
are deliberate guardrails, not behavior established by this reference.
There is no tenant session, elevation, audit delivery, API request or
machine-side action in the oracle.
