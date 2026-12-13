# Static application metadata for a private demo

`appshape` is a pure Go handoff, **not** a deployment command. Its input is
an argument slice such as:

```text
app create shop.example.test --team east --project shop --environment production --type static
```

1. `Parse` requires each named pair explicitly, in any order. It lowercases
   ASCII names and trims surrounding ASCII spaces. Only bare names ending in
   `.test` are eligible (1–63 bytes per label, 253 total). Team, project and
   environment slugs are 1–40 ASCII letters/digits with internal hyphens.
2. The editor must authorize a **new opt-in demo profile**, verify its
   expected revision, and resolve exactly one complete owner chain in its
   transaction. Pass its three stored slugs, positive IDs and both foreign
   keys to `Creation.Bind`. A successful bind checks consistency, not authority
   or freshness. Do not reinterpret the existing [organization-only
   demo](../edit/demo.sql), which deliberately prevents app inserts.
3. `Creation.CheckAvailable` takes both complete sets of canonical names:
   applications and domain rows (including disabled aliases and redirects).
   Even a legacy application missing a primary reserves its name. Keep SQL
   uniqueness constraints. The check neither reserves a name nor proves the
   supplied inventory complete.
4. Use the returned record, not raw arguments. App and primary belong to a
   single transaction. The caller supplies the app creation/update timestamps
   (same local ISO value), the generated app ID for the primary, and the
   primary's UTC timestamp (seconds with offset). Do not publish either
   alone. Never use an imported, live or operator-owned inventory as a target.

## What this matches

The reference is Noust 4.3.0 (`7dc982b8`): [explicit placement](../../src/noust/cli/commands/team_common.py),
[TeamStore.resolve_target](../../src/noust/core/teams/repository.py),
[ownership_target](../../src/noust/core/teams/ownership.py), and
[App, NoustStore.create_app and domain_owner](../../src/noust/core/store.py).
The reference directly creates a static record, **not** the upstream
[webapp create](../../src/noust/cli/commands/webapp.py) workflow.
No source, artifact path, commands, variables, service, port, live status,
DNS, TLS or Git operation is accepted or performed. Verifying prebuilt bytes,
if needed, is a separate responsibility; this package cannot attest to them.

- The test explicitly uses `app_type="static"`, `is_static=true` and
  `ssl_enabled=false`. TLS defaults to **true** in Python, so the override
  is intentional. Path and source use empty strings, not host paths.
- The other stored settings follow Python defaults: `unknown` status,
  `inplace`, five retained releases, backup-before-update on, zero-downtime
  off. No branch, tags pattern, port, deployment time, limits, health settings,
  webhook, active color or preview parent. The ordinary primary has no port,
  is enabled and has certificate policy `shared`; this is **not** a certificate.
- The [snapshot reader](../state/apps.go) reports the display label `static`,
  stored status `unknown`, no source URL or live service flags. The
  [domain reader](../state/domains.go) must see a stored, not synthesized,
  primary. The tests check the full app DTO, order and scoped results for
  two different teams with a project named `shop`.

## Reproduce

Run `go test -race ./internal/appshape` with CGO for the disposable SQLite
readback. The parser and binding tests also run without CGO. The
[viewer schema](testdata/view.sql) is a test subset, not a migration.
No Go command here depends on or executes Python.

For an independent comparison from the repository root, use the pinned,
trusted Python sources in a full checkout and the existing Noust Python
test environment. The test-only [oracle](testdata/oracle.py) uses the
[synthetic owners](../projectshape/testdata/seed.sql), a fixed clock and only
in-memory application/domain and owner tables. It also checks a missing
cross-team selector and rollback when the second insert is denied.

```sh
python -IB internal/appshape/testdata/oracle.py src | cmp - internal/appshape/testdata/reference.json
```
