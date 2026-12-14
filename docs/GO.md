# Noust Go: local migration checkpoint

This is a **side-by-side implementation**, not a replacement for a running
Noust server. The original Python 4.3.0 entry point, installers, project
metadata, schema, tests and React distribution remain in place. The Go binary
never invokes Python, a package manager, a service manager or a deployer.

## Build and verify

Use an unprivileged Linux user, Go 1.23.0 or later, CGO and a C compiler.
The tested toolchain is Go 1.23.12 linux/amd64. SQLite is compiled from the
version pinned by `go.mod` and `go.sum`. The same files pin the YAML parser
(`go.yaml.in/yaml/v4` v4.0.0). Node and Python are not needed to
build or run this binary.

```sh
go mod download
go mod verify
go vet ./...
go test -race -count=1 ./...
bin=$(mktemp -d)/noust-go
CGO_ENABLED=1 go build -buildvcs=false -trimpath -o "$bin" ./cmd/noust-go
"$bin" --version
"$bin" --help
```

Keep the shell open to use the binary below. These workflows are independent.
Never point them at a live production deployment.

## Preview pnpm workspace impact

```sh
"$bin" workspace impact "$PWD" --changed packages/ui/src/button.ts --json
```

[Preview affected Node and Next.js apps](go-workspace-impact.md) in a
supported local pnpm/Turborepo workspace. The command reads descriptors,
not changed files. It does not run Git, install packages or deploy anything.

## Browse shipped recipes offline

```sh
"$bin" recipe list --origin shipped --query "password manager" --category security
```

[Search the 440 shipped cards](go-shipped-recipes.md) without a snapshot
or a server. Availability describes the pinned catalogue. Test labels
refer to past harness runs, not a test or installation on your machine.

## Check the fresh schema

```sh
"$bin" snapshot schema-check
```

[Build and check the full SQLite catalogue](go-fresh-schema.md) in private
memory. This takes no input and discards the result. It verifies the
183 application tables and seed metadata, not an existing database,
installer or server behavior.

## Rehearse a complete registration in memory

```sh
"$bin" snapshot trial --team default --project shop --environment staging --domain shop.example.test
```

[Exercise the canonical owner and app tables](go-owner-trial.md) using
one new project, its Production label, a staging label, one static app
and its primary domain. The command verifies the joined rows and discards
the entire database before returning. It needs no project files, account
or data directory, and it does not deploy or serve the app.

## Move a sample app and undo the change

```sh
"$bin" snapshot move-trial shop.example.test --team default --project default --env production
```

[See which rows follow the app](go-app-move-trial.md) from the shop
project to another project on the same team. The trial commits the move
and then reverses it in a fresh memory store. It verifies the direct
preview, sites, databases and scheduled-backup records without touching
an installation, running jobs or changing permissions.

## Try projects without a database import

[Create and undo a synthetic project](go-project-rehearsal.md) with
`snapshot demo --root NEW`. Use the Go binary alone to create a project
with its default environment, add a staging label, rename, list and roll
back the complete file. No host resources or permissions are created.

For an application example, [register an inert static app and its primary
name](go-static-app-demo.md) in a **separate** new demo with
`--profile static`. Inspect its owner chain and undo both records together.
No app files, serving, DNS or credentials are involved. To check the
registration against a v1 manifest, [compare the pinned static owner
graph](go-manifest-static.md) with `manifest plan - --static-root`.

## Explore a disposable copy

Use an **offline**, closed, operator-controlled v18 SQLite backup. A hot file
copy is not a valid backup. Do not open a live database, a production
configuration directory, or a file another process could change. The viewer
does not lock against writers, migrate a schema, reconcile jobs or create a
missing database. The snapshot file must be 0400 or 0600, regular, without
symlinks or SQLite sidecars. Treat the copy itself as sensitive.

For a first run with no private data, the benchmark seeder creates twelve
fictitious static applications and 36 deployments using the original Python
store. This step alone needs a disposable Python environment and the
[benchmark dependencies](../bench/README.md). From the repository root:

```sh
umask 077
repo=$PWD
work=$(mktemp -d)
python3.12 -m venv "$work/venv"
"$work/venv/bin/python" -m pip install --only-binary=:all: -r bench/requirements.lock
export NOUST_DATA_DIR="$work/sample"
mkdir "$NOUST_DATA_DIR"
(cd "$NOUST_DATA_DIR" && HOME=$PWD PYTHONPATH="$repo/src" \
  "$work/venv/bin/python" -B -P "$repo/bench/seed.py")

"$bin" list --tag blue --json
"$bin" status site01.example.test --json
"$bin" history site01.example.test --limit 2 --json
"$bin" cron history --limit 5 --json
"$bin" team list --json
"$bin" project list --json
"$bin" environment list --json

"$bin" web token --new > "$work/viewer-token"
"$bin" web start --host 127.0.0.1 --port 8080 --token-file "$work/viewer-token"
```

Open the printed URL (`/login?with=token&next=/apps`) in a separate browser
profile. Use the random **viewer token** saved above, not a Python login,
Python's `web-token` hash, a server key or a production API token. Keep that
file private and outside source control. Scripts can also use it as a Bearer
credential. The viewer reads the file on each API call: replace it atomically
with a newly generated private token to invalidate old sessions. The server
never prints this token. Ctrl+C stops the process.

* Bind only to 127.0.0.1 or ::1, directly on a trusted workstation. There
  is no external listener, TLS, trusted proxy, CORS, daemon or service mode.
  Browser cookies are host-wide, **not** port-isolated. Don't share that
  host/profile with untrusted services. Go uses separate `noust_go_session`
  and `noust_go_csrf` cookies to avoid replacing the Python session.
* One operator sees the **entire** snapshot. Team, project, environment,
  tag and domain parameters filter data but do not grant or limit access.
  Viewer credentials never inherit account or tenant privileges. Login
  sessions live only in memory (12 hours absolute, 30 minutes idle).
  Browser and bearer sessions must echo the CSRF value to log out.
  Account → Sign-in security can sign out one other viewer session or
  all other live sessions from the same viewer credential. Both controls
  require an issued session and its CSRF value, not the raw viewer token.
  The current session stays signed in; use the normal Sign out for it.
  The single-target selector is exactly the 12 lowercase hex characters
  shown in the list. There is no sign-out-everywhere operation. These
  changes affect only future authentication in this viewer process; they
  do not change the snapshot, rotate a token or sign out Python accounts.
  No account passwords, MFA, persisted sessions, privilege escalation,
  break-glass behavior, production access controls or compliance guarantees.
* The UI is the unchanged bundled console. The application list, tags,
  deployment history and their underlying read routes are available.
  Unsupported controls and links can still appear. Machine readings are
  unavailable and the real-time indicator may show “Reconnecting.” These
  are **not** readings of the source server or errors to fix by changing
  its configuration. No live stream, queue, shell or host actions run.
* `list`/`ls` reports static sites as static and other service health as
  unknown. `status`/`info` describes saved state, not a running process.
  `history` is a Go-only command. Command lines, secret values, free-text
  logs and other sensitive fields are deliberately unavailable.
  [Panel data](../internal/panel/README.md) · [Job fields](../internal/jobs/README.md)

## Recorded application domains

Run `noust-go domain list site01.example.test` with a **closed v18 backup**.
Pass the application's bare primary name, not an alias, URL, port, numeric
address or wildcard. ASCII selectors are case-insensitive. The report lists
the primary first, then aliases, then redirects. It includes disabled names
and recorded wildcard aliases. “Enabled” is a saved setting, not evidence
that a domain resolves or serves traffic.

With `--json`, the report contains `snapshot: true`, the normalized `app`,
`synthesized_primary` and `items` with just `domain`, `kind` and `enabled`.
If the app exists but its primary row is missing, the first item is inferred
from the app name and marked in the table or by `synthesized_primary: true`.
No other application is guessed. Unknown owners, missing or inconsistent
domain metadata, and inventories above 2,048 names including any inferred
primary fail without returning a partial list.

This CLI-only view never checks DNS, HTTP, routing, certificates or
registration. It does not expose ports, providers, registration details or
the other live fields of Python's full report. No corresponding HTTP route
or change to a domain is enabled.

## Recorded application services

[`service list --snapshot --app APP`](go-recorded-services.md) lists saved
names, enabled flags and statuses for one fully scoped application. Filter
by `--status active|inactive|failed` and `--enabled yes|no`, or add `--json`.
This Linux-only report requires owner-private 0700 copy and state directories
and a single-link 0400 or 0600 backup. Empty means no matching linked
records, not no running services. There is no live probe or service action.

## Recorded restore drills

[`backup drills DOMAIN --limit 10 --json`](go-recorded-backup-drills.md) shows
saved results for a single primary domain from the same kind of private
Linux copy. A previously used domain may include results from an earlier
owner. The newest recorded success is chosen by row ID across the entire
domain history, even outside the requested page. This does not run a drill,
inspect a backup, check recovery or read scheduling settings.

## Recorded one-time tasks

Use `noust-go cron history` to inspect **completed one-time tasks** in the
closed snapshot. The table shows the row ID, scheduled time with its saved
offset, outcome, exit code and late flag. Use `--json` for the start, finish
and retirement timestamps and the `ok` flag. Unknown times and exit codes
are null. No task name, command, output, application, user, service or
working directory is returned, and there is no lookup by name.

`--limit N` accepts 1–500 (default 100). The report sorts by the recorded
`run_at` text descending, then by descending ID, matching the source ledger.
`total` counts all captured rows before the limit. The JSON field `days: 30`
describes the original server's retention policy. This command does **not**
use the workstation clock to filter or delete older rows. Missing or
unreadable history is an error, not an empty list.

This is a CLI report only. It cannot run, schedule or reschedule tasks.
The panel's `GET /api/cron/history` remains unavailable: its full response
includes task names and captured output, which this read deliberately omits.

## Operator history

Three additional read-only routes use the same private viewer credential
and also work under `/api/v1`. They add no production server or settings
permissions. They never contact a remote release site or a notification
provider.

* `GET /api/system/changelog?limit=10` reads the 40 releases bundled with
  **upstream Python 4.3.0**, newest first. The optional `since=X.Y.Z` is
  exclusive; `limit` is 1–60. Here `current_version` identifies the package
  whose notes are shown, not the Go viewer or the machine.
* `GET /api/system/release-notes?version=4.3.0` looks up an exact bundled
  version. An absent version returns `available: false`, a null entry and
  an offline reason. The URL is always empty. Both notes routes include
  `X-Noust-Notes-Source: bundled-upstream`. Release text describes prior
  software; the viewer does not execute any of it.
* `GET /api/notifications/deliveries?state=failed&limit=20` returns
  [redacted delivery history](../internal/notifications/README.md).
  It labels the result `snapshot: true`; global counts ignore the filters.
  No message, recipient, channel name, raw error or payload is returned.
  An absent or invalid ledger is unavailable, not proof of zero deliveries.
  No retry or send is possible. The original settings UI needs additional
  live configuration and is not promised to work with this smaller shape.

## Recorded run form

In **Applications → Overview**, the [How it is running](go-recorded-app-runs.md)
card can show a recorded server or container configuration. The heading is
from the bundled panel, not evidence of a running process. Image references
stay private. No Docker access, service probe or deployment is enabled.

## Captured app triggers

The following GETs use the existing private snapshot credential. All
successful responses include `X-Noust-App-Trigger-Source: snapshot`.

* `/api/apps/site.example.test/webhook/received?limit=50` reads recorded
  inbound outcomes in descending ID order. The limit is 1–100. `total`
  is the number of returned rows; `count` can represent folded events.
  No branch, job, external delivery ID, payload or free text leaves the
  snapshot. This does not enable webhooks, retries or the live status UI.
* `/api/apps/site.example.test/source-options?snapshot=1` reports stored
  flags and watch-pattern count, not paths. Null `watch_paths` means
  withheld; an empty array means none.
* `/api/apps/site.example.test/update-schedule?snapshot=1` reports saved
  schedule intent. It cannot say whether a timer runs or when it will next
  run. Unrecognized calendars, next-run time and private details are null.

The two settings views require **exactly one** `snapshot=1` and return
`snapshot: true` and `editable: false`. Omission retains the prior 404:
the original React forms would otherwise treat that response as editable.
Malformed opt-ins are rejected. No writes or control paths are enabled.
The versioned `/api/v1` aliases have the same rules.

## Native dry runs

Use [manifest validation and preview](go-manifest.md) with a v1 manifest.
Input is JSON by default. Use `--format=yaml` for YAML. For example, after building the executable above:

```sh
printf '%s\n' '{"version":1,"applications":[{"domain":"shop.example.test","source":"https://example.test/shop.git"}]}' |
  "$bin" manifest validate - --json
printf '%s\n' '{"version":1,"applications":[{"domain":"shop.example.test","source":"https://example.test/shop.git"}]}' |
  "$bin" manifest plan - --empty --json
printf '%s\n' 'version: 1' | "$bin" manifest validate - --format=yaml --json
```

These examples read stdin only. No server or source URL is contacted.
For an existing synthetic project inventory, [compare a manifest against
a pinned demo](go-manifest-demo.md) instead of using `--empty`. The example
takes the pending action count from 2 to 1 to 0 and back to 2 after a
whole-file rollback. Neither mode can apply the manifest, deploy resources
or compare with a running machine.

The [schema rehearsal](../internal/upgrade/README.md) can test structural
v16 → v17 → v18 changes **in memory** on Linux. Start with a previously
verified, closed, dedicated standalone copy called `snapshot.db`. Confirm
the SHA-256 from the copy's trusted provenance; do not use an active
installation, dashboard export, arbitrary SQLite upload or online backup
that needs sidecars. Then run:

```sh
"$bin" snapshot rehearse --from /absolute/private/snapshot.db --sha256 "$verified_sha256"
```

Use a 0700 directory and owner-only 0400 or 0600 regular file, no links,
no sidecars and at most 32 MiB. WAL-mode images are refused. Only the
canonical structural baseline and recognized successor layouts are
accepted. A successful report describes the discarded in-memory copy.
The input is unchanged. No database is exported, replaced or installed.

For an actual file output, [upgrade a pinned fictional v15, v16 or v17
fixture into a new sealed v18 SQLite copy](../internal/upgrade/README.md#write-a-sealed-v18-copy-from-the-synthetic-v17-fixture).
It is a separate offline command with an exact fixture digest allowlist,
not a general upgrade path. The original remains byte-for-byte intact.

A separate [synthetic v17 ownership-only profile](../internal/upgrade/README.md#rebuild-a-trusted-synthetic-v17-owner-only-copy)
rebuilds a verified owner graph from trusted typed rows. It never migrates
a real app, account, or live database.

## Static test backups

[Inspect or stage a private test archive](go-backup-local.md). The native
`backup inspect-local` command reports aggregate counts only. The separate
`backup stage-local` command can create a new, unserved, owner-private
directory under `/tmp` after verifying a trusted digest and byte count.
Neither command activates a release or restores a production backup.

## Review a static site

To catch a wrong owner or stale release, [verify a registration and
selection together](go-bound-site.md). `site review-local` checks both
private roots and issues a review. Repeat the pins with `site verify-local`
to check it again. This does not deploy the app or make a routing change.

For a complete local round trip, [export an unsigned test archive and
verify the staged copy](go-site-backup.md). Only `site backup-local`
writes an archive. No files in either workspace are changed.

Use [`site plan-local`](go-site-plan.md) to check an existing private
selection against its ID, tree and index digests, then preview a
synthetic `.test` site in JSON. Only the selected root index is supported.
Tenant IDs and the domain are declarations, not account checks. No server
is started and no configuration is written.

## Review a PostgreSQL fixture

[`database plan-local`](go-database-plan.md) reads a complete, digest-pinned
synthetic JSON fixture from stdin. It reports the ordered changes proposed
for provisioning or a fresh detached copy. It never opens a database,
executes SQL, reads a dump, creates credentials or applies the review.

## Review variable placement

[`variables plan-local`](go-variable-plan.md) uses one pinned synthetic
JSON document on stdin to compare application variable **names** and
preview build and runtime audiences. It does not read variable values,
load an environment file, resolve providers or apply changes.

## Components still under test

The [schema and storage lab](go-owner-session.md) compares two partial
in-memory schemas with a synthetic role catalogue and checks durable
revocation after reopening. It does not create a server or a login.

Run the [scoped-session lab](go-scoped-session.md) to verify in-memory
expiry, renewal, revocation and rechecking of a synthetic authorization
before a simulated action. This is not a user login or viewer change.

Run the [service lifecycle lab](go-service-lifecycle.md) to exercise
scoped role checks, refusal handling and recovery after a lost reply.
Its controller consumes only scripted observations; there is no host
adapter or service command.

Run the [PostgreSQL review lab](go-postgres-review.md) for an existing
non-static application. JSON and YAML manifest comparison, a scoped role,
provisioning and isolated-copy decisions share a synthetic fixture.
No database is opened, installed or changed by that test.

Run the [end-to-end recovery lab](go-static-recovery.md) on a disposable
Linux fixture. It checks archive pins, scoped decisions, queue barriers,
selection, rollback and manager restart. This is a conformance test, not
a new CLI or network operation. No production account or backup is used.

The [static preview test](go-static-preview.md) then pairs the release
facts with a text-only Nginx plan and probes a private index on an
ephemeral test socket. This does not render HTML or install a web server.

* [Scoped access checks](../internal/accessgo/README.md) model permission
  decisions for one already-authenticated account. They are not the Go
  viewer's live credential source or an account migration.
* The [static activation controller](go-control-plane.md) exercises typed
  lifecycle decisions, journal updates, recovery and cancellation against
  an in-memory adapter. Only its selection logic is reused for explicit
  rollback in the [private workspace](go-static-handoff.md), not the
  controller's injected service or journal interfaces.

Use the [cutover checker](go-cutover.md) to reconcile HTTP surfaces and
measure the remaining gap. `go run ./cmd/noust-portcheck --require-full`
is **supposed to fail** until the production parity requirements are met.

## What has and hasn't moved

The [operation ledger](go-api-coverage.tsv) classifies all **1,257**
method/path pairs in the current [4.3 contract](../panel/openapi.json).
The older compatibility floor is not a count of current operations.
This build exposes **37** restricted operations: 21 snapshot projections,
9 viewer session/bootstrap operations, 4 local reference reads, the
narrowed OpenAPI and 2 opt-in projections. **1,220 are unsupported.**
None is declared at full production parity. These are mapped surfaces,
not a claim of behavioral parity. Both `/api` and `/api/v1` reach the same
handler. Authenticated `GET /api/openapi.json` describes only this build;
`GET /health` tests liveness, not a deployment.

Unsupported commands fail rather than delegate. Unknown API routes never
return HTML success. Unsupported mutations fail, missing data is not
invented, and operations held only in the Python process are not a live
queue in Go. No Python provisioning, deployment engine, installer, live
monitoring, fleet, webhooks, account migration, remote execution or service
integration is implied. Keep using the original system for those workflows.
Changing the binary does not convert the server.

The [imported metadata rehearsal](../internal/edit/README.md) is a separate
**writable** CLI workflow for a new, private copy only. It supports tag
add/remove/set and team, project or environment display-name changes. A
pinned digest, private backups and rollback protect the local selection.
No corresponding HTTP mutations are enabled.

The [private local release rehearsal](../internal/release/README.md) is an
independent, **writable** Linux CLI workflow. A fresh isolated root can
plan, stage and verify a pinned, prebuilt static tree, atomically change
its own relative `current` link, and roll it back. These operations neither
read the SQLite snapshot nor build, execute or upload staged content.
For a reviewed source, use the [pinned handoff](go-static-handoff.md):
`review-local`, `publish-local`, `inspect-local` and `rollback-local`.
For an optional [one-request delivery check](go-local-release-check.md),
`release check-local` verifies the selected index with GET or HEAD on a
private loopback pair. It prints a receipt, not page content. It does
not expose a URL, host a site or use the static demo inventory.

## Reproducibility and source

Run `go generate ./internal/contract` to regenerate the restricted OpenAPI and
ledger from the current schema. The tests check drift and exercise every
declared operation over loopback under both API prefixes, including anonymous
refusal of private routes. The static role and app-type catalogs are 4.3
reference metadata, not live authorization or execution capability.
The [benchmark](../bench/README.md) checks matching synthetic read responses;
it cannot establish resource consumption for features that are not ported.

Derived from Noust by Yago López Prado and contributors, Python base
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. The Go adaptation is dated
2026-12-13 and remains [AGPL-3.0-or-later](../LICENSE). Retain the upstream
[NOTICE](../NOTICE), [Go dependency notices](GO-NOTICES.txt), bundled
[console notices](../src/noust/web/static/third-party-licenses.txt), and
other applicable licenses. When distributing a binary or offering a modified
version over a network, make its matching corresponding source and build
instructions available to users. This repository contains the Go source,
the original panel source and its checked-in distribution.
