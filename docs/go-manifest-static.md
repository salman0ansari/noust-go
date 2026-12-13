# Check where a static application is registered

Use this when a domain should belong to a particular team, project and
environment in a [private static demo](go-static-app-demo.md). The report
counts matches, missing domains and domains recorded under another owner.
It **does not** move, create, serve, deploy or contact an application.
It cannot compare a live installation, imported backup or project-only demo.

## Try a missing, matching and misplaced registration

[Build the native CLI](GO.md#build-and-verify) as an ordinary Linux user.
Keep `$bin` set in the same shell. This example creates its own private
workspace and uses its preseeded `shop` project, which exists in both
teams. It does not require a database import, account, network or Python.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d)
  root="$lab/inventory"
  db="$root/state/noust.db"
  pin() { sha256sum "$db" | cut -d' ' -f1; }
  compare() {
    printf '%s\n' "$1" |
      "$bin" manifest plan - --static-root "$root" --expect "$2" --json
  }

  east='{"version":1,"applications":[{"domain":"shop.example.test","type":"static","team":"east","project":"shop","environment":"production"}]}'
  other='{"version":1,"applications":[{"domain":"shop.example.test","type":"static","team":"default","project":"shop","environment":"production"}]}'

  "$bin" snapshot demo --root "$root" --profile static
  before=$(pin)
  compare "$east" "$before"

  "$bin" snapshot edit --root "$root" --expect "$before" -- \
    app create shop.example.test --type static \
    --team east --project shop --environment production
  after=$(pin)
  compare "$east" "$after"
  compare "$other" "$after"

  "$bin" snapshot rollback --root "$root" --expect "$after" --to "$before"
  compare "$east" "$before"
)
```

The four reports should show:

| Comparison | matched | missing | wrong_owner | complete |
| --- | ---: | ---: | ---: | --- |
| Before registration | 0 | 1 | 0 | false |
| Registered under `east` | 1 | 0 | 0 | true |
| Same domain and project, requested team `default` | 0 | 0 | 1 | false |
| After whole-file rollback | 0 | 1 | 0 | false |

The example obtains a pin immediately after each of its own writes.
For a later check, review `snapshot status --root ROOT` and supply the
selected `sha256` explicitly. A retained but unselected backup, a changed
pin or an incomplete lineage refuses the comparison. Never auto-refresh
a stale pin and retry against different data.

## Contract

- Supply `version: 1` and 1–200 `applications`, each with exactly five
  fields: `domain` (bare `.test` name), `type: static`, `team`, `project`
  and `environment`. Explicit [YAML](go-manifest.md) uses `--format=yaml`;
  JSON is the default. The input cap is 1 MiB. Do not supply sources,
  tags, a project block, variables, credentials, TLS settings, even nulls,
  or optional fields. There is no implicit format fallback.
- Choose exactly one inventory. `--empty` and `--demo-root` retain their
  original meanings. `--static-root` accepts only the dedicated static
  profile. It takes the editor lock, reads the complete verified graph and
  compares the declared primary names and their three owner slugs. Other
  registrations are not missing declarations and are not flagged for deletion.
- Valid comparisons return 0 by default. Add `--check` to return 1 when
  any identity is missing or under the wrong owner. Both cases include
  a report. Invalid documents, stale pins or unavailable state return 1
  with an error and **no report**; invalid flags return 2. Use `--json`
  for an explicit `complete` boolean, counts and the inventory hash.
- The [underlying planner](../internal/manifest/README.md) can emit
  warnings or relocation suggestions. This command does not print them,
  names, actions or change digests. A complete result means only that
  the declared registrations match, not that a site works or is deployed.

[Checking a release over loopback](go-local-release-check.md) is an
independent command over a separate private release directory. There is
no automatic connection between a registration and a release.

Run `go test -mod=readonly -race -count=1 -run '^TestManifestStatic' ./cmd/noust-go` for the JSON/YAML fixture matrix, rollback, argument and
profile checks. The tests use only synthetic local records.
