# Job history in a closed snapshot

Mount `jobs.Wrap` **inside** the loopback viewer's authentication gate. Its
only principal is a read-only operator who sees the entire snapshot. This
includes jobs for since-deleted applications and server-wide jobs. A domain
query narrows results; it does not provide tenant isolation. Do not connect
this handler to account, team, project or production credentials.

Every response handled here carries `X-Noust-Job-Source: snapshot`. The
outer gate handles authentication and the `/api/v1` alias.

| Authenticated GET | Meaning |
| --- | --- |
| `/api/jobs` | History ordered by `created_at DESC, id DESC`. Optional exact `domain` and `status` filters precede `limit` (1–100, default 50). `total` is the page size. `active` counts all rows recorded as pending or running, independent of filters. |
| `/api/jobs/{job_id}` | One recorded job. Use 1–36 lowercase hexadecimal characters. A missing ID returns 404. |
| `/api/jobs/active` | All rows **recorded** as pending or running, in SQLite rowid order. Both counts are the number returned. This is not a live queue. |
| `/api/operations/active` | **501, unsupported.** The Python operation registry only exists in process memory. A database cannot tell whether any such operations are running. |

Use `pending`, `running`, `completed`, `failed` or `cancelled` for `status`.
The display `state` maps pending to queued and completed to succeeded.
Unknown status or invalid ID returns 400, invalid limit 422. Missing or
unreadable job history returns 503, not an empty success. The unpaged
active read refuses more than 2,048 matching rows rather than pretending a
truncated list is complete.

## What the snapshot cannot tell you

Noust 4.3.0's Python job manager supplies the live active list, active count
and queue fields. The viewer does not start, query or reconcile that
manager. Recorded jobs can be stale. An active row is marked in
`current_step`; it has no live progress, waiting reason, queue position,
cancel request or cancellation capability. There is no log, queue,
execution, cleanup, retry or cancellation endpoint here.

The job's original free-form name, description, actor, errors, program
output, log path and logs are never selected. Only a signed 64-bit integer
`deployment_id` is projected from result JSON. Metadata contains at most a
validated domain. English labels and translated title codes are derived
from the 35 known job types and domain, not parsed from stored text.
Unknown types use the generic task label. Fleet and database backup titles
therefore omit details only available in free text.

## Verification

The reference is Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`:
`src/noust/web/api/{jobs,operations}.py`, `web/jobs.py`, and
`core/{store,delivery_queue,job_titles,server_text}.py`. The test fixture
uses its `JOBS_SCHEMA_SQL` with synthetic rows. From the repository root:

```sh
go test -race ./internal/jobs ./internal/state
```

Tests exercise authenticated and anonymous requests against a temporary
database through the real viewer gate using HTTP test recorders. No
running installation, network listener or external credentials are needed.
