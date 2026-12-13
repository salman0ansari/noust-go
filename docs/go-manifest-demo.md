# Compare a manifest with a disposable project inventory

You can check for missing projects and environment labels without starting
a server. The comparison reads an explicit, SHA-256-pinned
[`snapshot demo`](go-project-rehearsal.md) generation on Linux. It cannot
read ordinary imported snapshots as demo inventory, change the database,
apply a plan or create a team.

## Watch the count go from 2 to 1 to 0 and back to 2

[Build the Go binary](GO.md#build-and-verify), keep `$bin` set, then run
this example as an ordinary Linux user on a private local filesystem.
Only `snapshot demo`, `snapshot edit` and `snapshot rollback` write files.
Each `manifest plan` call compares the **same** desired state from stdin.

```sh
(
  set -eu
  umask 077
  root=$(mktemp -d)/books-demo
  pin() { sha256sum "$root/state/noust.db" | cut -d' ' -f1; }
  plan() {
    printf '%s\n' '{"version":1,"projects":[{"team":"east","project":"books","environments":["production","staging"]}]}' |
      "$bin" manifest plan - --demo-root "$root" --expect "$1" --json
  }

  "$bin" snapshot demo --root "$root"
  seed=$(pin)
  plan "$seed"                   # 2: project.create + environment.create

  "$bin" snapshot edit --root "$root" --expect "$seed" -- \
    project create Books --team east --slug books
  project=$(pin)
  plan "$project"                # 1: staging is still missing

  "$bin" snapshot edit --root "$root" --expect "$project" -- \
    environment create Staging --team east --project books --slug staging
  stage=$(pin)
  plan "$stage"                  # 0: both labels now exist

  "$bin" snapshot rollback --root "$root" --expect "$stage" --to "$seed"
  plan "$seed"                   # 2: exactly the first report again
)
```

A new project automatically creates `production` in the same transaction,
so it is **not** a third action. After rollback the inventory bytes and
the action list match the initial state. The example takes pins immediately
after its own writes in a fresh single-operator directory. For other
comparisons use `snapshot status --root ROOT` first, review `demo: true`
and the selected `sha256`, and supply that pin. Never auto-retry a stale
pin against whatever happens to be active now.

## YAML and check mode

Pass `--format=yaml` explicitly for a YAML document. `--json` selects the
output format independently. For example, with your own reviewed `root`
and `sha` for a demo:

```sh
"$bin" manifest plan - --format=yaml --demo-root "$root" --expect "$sha" --check --json <<'YAML'
version: 1
projects:
  - team: east
    project: books
    environments: [production, staging]
YAML
```

With `--check` a valid report with pending actions exits **2**. A complete
no-change report exits **0**. An unknown team is a warning, never a team
creation or a complete match: check `complete` even on a report with
actions. An incomplete zero-change report exits **1**. Without `--check`
a successfully generated report exits 0. Invalid flags exit 2 without a
report. A failed read, invalid document, stale selection or refused
workspace exits 1 without a report. Errors don't include selectors or
filesystem paths.

## What it compares

* Use v1 with just `version` and a nonempty `projects` list. Each item
  needs explicit `team` and `project` slugs; `environments` is an optional
  list of slugs. At most 200 projects and 200 listed environment entries
  across the whole input. [Input limits and YAML rules](go-manifest.md)
  still apply. Owner keys and environment slugs within each project must
  be unique after ASCII case normalization. No name field, null section,
  other resource declarations, file reference or inferred owner.
* This is an **additive** comparison. It checks only declared slugs under
  their exact parents, not display names or removals. Matching the same
  slug under another team does not satisfy the declaration. The editor's
  limit of 16 generations still applies; the planner does not reserve
  space, check remaining quota or promise that a change will succeed.
* The plan takes a point-in-time copy of the verified owner graph while
  holding the editor lock. Busy, damaged or unverified workspaces fail
  closed; no fallback to `--empty` or `NOUST_DATA_DIR`. `inventory_sha256`
  is the selected file's pin. `digest` identifies only the ordered planned
  actions, **not** input bytes, warnings or authorization to apply. No
  target names, values or raw warnings are emitted. No network or server
  account is involved.
* `--empty` remains a separate hypothetical comparison. Do not combine
  these inventory options.

To verify locally, run:

```sh
go test -race -count=1 -run 'Test(Manifest|DemoInventory|ProjectDeclarations)' \
  ./cmd/noust-go ./internal/edit ./internal/manifest
```
