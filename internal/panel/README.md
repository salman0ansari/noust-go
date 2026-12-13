# Console renderer

The inner handler serves the unchanged Noust 4.3.0 React build. Never expose
it directly. The CLI mounts it behind `gate.New` on loopback with a private
viewer credential and an operator-supplied, closed SQLite snapshot. The
principal can see the whole snapshot. Team, project and environment filters
are not access controls.

| GET | Source |
| --- | --- |
| `/health` | HTTP liveness only |
| `/api/apps`, `/api/apps/{domain}` | Inventory, ownership, tags and latest deployment from the snapshot |
| `/api/apps/{domain}/runs` | Recorded run form for the Overview card, not live service or container status |
| `/api/apps/types` | 22 display names and default ports from the upstream registry |
| `/api/tags`, `/api/apps/{domain}/tags` | Tags grouped by application or by tag |
| `/api/deployments`, `/api/deployments/{deployment_id}` | Filtered and paginated deployment history, or one row |
| `/api/apps/{domain}/webhook/deliveries` | Webhook attempts among the application's 200 most recent deployments |
| `/api/apps/{domain}/webhook/received` | Recorded inbound deliveries, including ignored pushes and folded refusals |
| `/api/apps/{domain}/source-options?snapshot=1` | Saved checkout flags and watch-pattern count, not editable source settings |
| `/api/apps/{domain}/update-schedule?snapshot=1` | Saved schedule and last recorded outcome, not a running timer |

The outer gate canonicalizes the `/api/v1` alias. The registry is **metadata
only**, not a runtime probe or an executable deployer. The snapshot cannot
establish live service status, offer rollbacks or provide logs, shell access,
secret values or deployment actions. The original React bundle contains
controls and links beyond these reads; their presence does not mean those
operations are available. Unknown machine endpoints never return the HTML
shell.

The tag routes and webhook-history app check read only application domains and
tag assignments from the same snapshot. An invalid unrelated field such as an
app port can still fail the full inventory read without blocking tags or
webhook history. Viewer access, domain validation and the 200-deployment
history window are unchanged.

## How an application runs

The Overview card can request `GET /api/apps/{domain}/runs` (or its
`/api/v1` alias) with the normal viewer credential. A successful response
has `X-Noust-App-Runs-Source: snapshot` and exactly four fields:

```json
{"domain":"pack.example.test","form":"container","via":"railpack","image":null}
```

For a server application, including static sites, `via` is null. For a
container it is `compose`, `dockerfile`, `image` or `railpack`. A legacy
container with no row in a valid settings table defaults to `dockerfile`,
as in Noust 4.3.0. **Image is always null**: this read does not fetch
private registry references or credentials, infer an active release tag,
or probe a host or Docker. Null does not mean no image is running. Other
fields the card may display come from existing app details, not this read.

The selected app must have one matching project, environment and team.
This consistency check is not Python's per-team authorization. A missing
app returns 404; an invalid domain, adopted app or literal `unknown` type
returns 400. An inconsistent owner, unsupported type (including unresolved
`auto`), malformed method or missing required schema returns 503.

The test fixture invokes the pinned Python `web/api/app_runs.py` handler
directly against a synthetic in-memory store, not an HTTP session. Of nine
cases, five successful bodies match directly, two deliberately omit the
image value, and two compare validation status only. To check the fixture
from the repository root with the pinned 4.3.0 sources and dependencies:

```sh
( set -eu
  d=internal/panel/testdata
  actual=$(python -IB "$d/app_runs.py" src)
  printf '%s\n' "$actual" | cmp - "$d/app_runs.json"
)
```

## Inspecting app triggers

The three trigger reads above use a closed snapshot, not a live forge,
repository or scheduler. The response header
`X-Noust-App-Trigger-Source: snapshot` identifies the source. They require a
bare, nonnumeric ASCII application domain. Unknown applications yield 404,
invalid names 400 without echoing the input, and missing tables or invalid
required data 503. There is no webhook dispatch, timer management or credential
access. These are narrower than the Python endpoints.

* **Received history:** `limit` defaults to 50, accepts 1–100 (last value
  wins) and yields 422 if invalid. Rows are newest ID first within the app.
  `total` is the page length; `count` includes folded events. Naive timestamps
  use the viewer's local timezone, not necessarily the original server's.
  Unrecognized provider/event labels are null. Branch, detail, job ID and
  delivery ID are always null. These rows cannot establish current webhook
  status or unlock the upstream setup screen.
* **Settings:** send `snapshot=1` exactly once. The upstream editor assumes
  successful reads are writable, so ordinary settings requests stay 404;
  malformed or repeated opt-ins yield 400. Responses add `snapshot: true`
  and `editable: false`. Only a missing row in a present, valid table means
  defaults. Source options show `watch_path_count` (0–100); `watch_paths` is
  `[]` if empty and `null` if patterns were withheld. Schedules distinguish
  stored `scheduled` and `enabled` flags from timer health. Only simple dated
  or weekday/time calendars up to 128 bytes are shown; other expressions can
  be null even for a saved schedule. `next_run` and `last_detail` are always
  null. A last deployment ID requires a matching row for this application.

## Refreshing the type labels

`types.json` is derived from the AGPL-3.0-or-later Noust registry at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, matching
`src/noust/web/api/apps.py:list_app_types`. To check a later upstream registry,
run this from the repository root in an isolated development environment
with the Python dependencies installed. Compare its output before replacing
the snapshot. Go builds do not run Python.

```sh
PYTHONPATH=src python - <<'PY'
import json
from noust.deployers.registry import available_types

fields = ("type", "name", "default_port")
types = [{name: entry[name] for name in fields} for entry in available_types()]
print(json.dumps({"types": types}, indent=2))
PY
```

`go test -race ./internal/panel` uses the real embedded build and opens a
temporary database seeded from `internal/state/testdata/snapshot.sql`. It
does not read credentials or state from a running Noust installation.
