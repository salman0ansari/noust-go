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
| `/api/apps/types` | 22 display names and default ports from the upstream registry |
| `/api/tags`, `/api/apps/{domain}/tags` | Tags grouped by application or by tag |
| `/api/deployments`, `/api/deployments/{deployment_id}` | Filtered and paginated deployment history, or one row |
| `/api/apps/{domain}/webhook/deliveries` | Webhook attempts among the application's 200 most recent deployments |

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
