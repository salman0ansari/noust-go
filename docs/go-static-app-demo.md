# Register a static app without deploying one

`snapshot demo --root NEW --profile static` creates a **new**, private,
synthetic inventory. Practice resolving an exact owner, registering one
static application and its primary name in a single transaction, and
undoing both. The result is metadata, **not a site**. No files are
deployed; nothing serves the name or contacts DNS, a certificate service,
a repository or a provider.

## Try the complete workflow

[Build the Go binary](GO.md#build-and-verify) and keep `$bin` set. Run
this as an ordinary Linux user on a private local filesystem. It starts
from fictional teams, not an existing installation. No Python seed,
token, account or server is required.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d)
  root="$lab/static-demo"
  db="$root/state/noust.db"
  pin() { sha256sum "$db" | cut -d' ' -f1; }

  "$bin" snapshot demo --root "$root" --profile static
  seed=$(pin)
  "$bin" snapshot edit --root "$root" --expect "$seed" -- \
    project create Books --team east --slug books
  project=$(pin)
  "$bin" snapshot edit --root "$root" --expect "$project" -- \
    environment create Staging --team east --project books --slug staging
  stage=$(pin)
  cp "$db" "$lab/before-app.db"

  "$bin" snapshot edit --root "$root" --expect "$stage" -- \
    app create books.example.test --type static \
      --team east --project books --environment staging
  registered=$(pin)
  NOUST_DATA_DIR="$root" "$bin" list --team east --project books --env staging --json
  NOUST_DATA_DIR="$root" "$bin" status books.example.test --json
  NOUST_DATA_DIR="$root" "$bin" domain list books.example.test --json

  "$bin" snapshot rollback --root "$root" --expect "$registered" --to "$stage"
  cmp "$lab/before-app.db" "$db"
  NOUST_DATA_DIR="$root" "$bin" list --json
)
```

* The project gets a `production` label automatically. The app belongs
  to **east / books / staging**, not to production or a similarly named
  project in another team. These labels do not grant access.
* The listing shows `Not deployed` and `healthy: null`. The stored status
  is `unknown`. The path is empty; there is no source, deployment, port,
  service, health probe, live status or TLS configuration.
* `domain list` shows exactly one stored primary (`synthesized_primary: false`). Its enabled flag is a record attribute, not proof of routing.
* Rollback selects the **entire** generation before registration. A
  successful `cmp` prints nothing. The last listing is empty; both the
  project and its staging environment still exist.

## Scope and guardrails

Only a fresh `--profile static` demo accepts `app create` after the
literal `--` of a pinned snapshot edit. All four options are required.
The owner selectors are explicit ASCII slugs. The domain is a bare
fictional name under `.test`, not a URL, wildcard, port or path. Only
`--type static` is allowed. There is no repo, branch, file input, launch
command, variable, credential, deployment, deletion or move operation.

The editor checks the complete owner chain and name availability before
writing, and requires exactly one new app and one corresponding primary
or neither. Duplicate or crossed selectors, stale pins, an active editor,
and damaged generations fail closed. The app timestamps use a deterministic
fictional sequence for the [pinned Python store comparison](../internal/appshape/);
they are not host activity times. The sample takes pins immediately after
its own writes in an isolated shell. For later edits review `snapshot status --root ROOT` first: look for `demo: true`, `profile: static` and
the selected `sha256`. Do not auto-retry against changed bytes.

The [ordinary organization demo](go-project-rehearsal.md) remains the
default. Static demos use a different catalog, marker and application ID.
There is no conversion or upgrade of existing roots, production data or
imported copies. Both profiles use the same trusted-user, private modes,
locking, whole-file rollback and 16-generation limit. The project-only
`manifest plan --demo-root` comparison and viewer reject the static
profile. For an [app ownership comparison](go-manifest-static.md), use
`manifest plan - --static-root ROOT --expect SHA` with this build.
Do not put these files into an older viewer or a server.

For a separate read-only check, [pair this registration with a private
release receipt](go-bound-site.md) and verify the same pins in a fresh
process. This does not update the app or change its deployment status.

## Verify

```sh
go test -race -count=1 ./internal/appshape ./internal/edit ./internal/state ./internal/cli ./cmd/noust-go
```

Tests include the three pinned Python owner and primary pairs, refusal of
the second insert, competing teams claiming the same name, old profile
and imported-copy refusal, retained history tampering, unchanged ordinary
snapshot output, read-only CLI checks and byte-exact rollback. There is
no new HTTP operation or live app creation.
