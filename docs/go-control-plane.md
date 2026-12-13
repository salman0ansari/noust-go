# Go control plane: existing static releases

[`internal/control`](../internal/control) coordinates the activation of an
**already built, previously served directory** for one static application.
It is an internal Go package with injected effects. Its execution and journal
interfaces have only an in-memory test adapter. The [local handoff](go-static-handoff.md)
uses the pure `Decide` function to classify an explicit older rollback target,
not the injected controller. No HTTP operation is enabled.

The existing [local release CLI](../internal/release/README.md) still
rehearses a different, stricter workflow on disposable, pinned files. Its
automatic rollback skips unserved stages. This controller follows the Python
application's immediate predecessor rule instead. Neither is an installer,
a daemon or a drop-in replacement for a production Noust server.

## Run the contract

With the Go toolchain specified by [GO.md](GO.md), from the repository root:

```sh
go test -mod=readonly -run '^TestActivationTranscript$' -v ./internal/control
go test -mod=readonly -race -shuffle=on -count=2 ./internal/control
go vet -mod=readonly ./internal/control
```

The [fixture](../internal/control/testdata/activation.json) follows one site
through four requests, without resetting the journal between them. The
first two releases have the same timestamp: the numeric suffix, not the
commit hash, makes the second one newer.

| Request | Current afterward | History, newest first |
| --- | --- | --- |
| Roll back from the panel | First | success, rolled_back, success |
| Select the second again | Second | success, success, rolled_back, success |
| Select the current release | Second | unchanged, no new row |
| Try an unhealthy first release | Second, after a second positive gate | failed, success, success, rolled_back, success |

Tests compare the order of selection, gate, metadata and recorder calls as
well as the final state. Other cases exercise schema confirmation, malformed
history, legacy releases, failed writes, concurrent callers, a changed
selection, cancellation and an unhealthy fallback.

## How it maps to Python 4.3.0

Source revision: `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.

1. [Release ordering](../src/noust/core/appdir/releases.py):
   `Decide` uses the UTC stamp, numeric sequence (default 1) and full ID.
   It validates the calendar date and accepts a seven-digit lowercase hex
   commit or `nogit`. It bounds a filename to 255 ASCII bytes.
2. [Activation](../src/noust/deployers/lifecycle.py):
   `Run` acquires the site's exclusive lease before reading the selection.
   The directory inventory, not the recorded status, determines what exists
   and which release is current. An empty target picks the immediately
   preceding release. A `built` row needs promotion; it is never silently
   skipped. A legacy directory without a row can be used. Selecting the
   current release is a no-op. A `failed` row still on disk is distinct from
   a never-served build in this direct activation path.
3. [History order](../src/noust/core/store.py):
   the adapter supplies up to 1,000 newest deployments for this application,
   by `started_at DESC, id DESC`. Find the first deployment for the target,
   then report later schema-changing **IDs**, sorted ascending, regardless
   of status. An older target outside the window requires confirmation for
   every change still visible. A known forward target can also be blocked.
   There is no schema migration or automatic confirmation.
4. [Recording](../src/noust/deployers/recorder.py):
   open an attempt before the compare-and-switch. Only a positive static
   gate commits the selection. Backfill missing legacy metadata, then
   atomically supersede the old active row and mark the selected one active.
   On a rollback also mark the departed release rolled back, pause automatic
   deployment, and mark the previous successful attempt, excluding the open
   attempt. Finish the attempt before releasing the lease. Bookkeeping
   failures set `RecordingIncomplete`; they do not undo a healthy switch.

## Failure boundaries

- An explicit negative gate marks the target failed and tries the previous
  selection. `Restored` requires a successful switch **and** a healthy
  fallback. The requested activation still returns an error and records
  failure. With no predecessor, a changed selection, an unsuccessful
  restore or an unhealthy fallback, the result is `NeedsInspection`.
- A probe error is not a negative verdict. Like the ordinary Python
  activation path it leaves the selection for inspection, without claiming
  either release healthy or marking the target broken.
- Go adds an explicit cancellation boundary. After publication but before
  a positive gate, cancellation attempts a compare-and-switch back and
  probes the fallback under a separate five-second context. Cancellation
  is recorded as failed with a marker, not a negative health verdict.
  After acceptance, bookkeeping completes without undoing the switch.
  Each cleanup context has a deadline; adapters must honor it.
- The site must be authorized and bound to the supported layout **before**
  calling this package. A lease must report an error on an unreadable
  inventory, never pass it off as an empty history or a missing legacy row.
  `SchemaConfirmed` represents an existing authorization, not a new grant.

No live datastore, service manager, filesystem switch, access policy,
recovery after process death, release promotion, process declarations,
image deployments, blue-green instances, migrations or notifications are
implemented here. The trigger is a history label only. No hook, command,
credential, URL, port or application path is supplied to the controller.
