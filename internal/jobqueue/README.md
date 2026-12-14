# Static job ledger (Go, Linux)

This package coordinates **synthetic** static-site jobs. It persists queue
decisions and outcomes, not deployable work. It contains no worker loop,
callbacks, commands, arbitrary payloads, network I/O, deployment adapter or
access to the Python store. Nothing runs in the background. No HTTP or CLI
operation is registered.

## Headless use

Run the public entry points from a test in this repository without a web
server or credentials:

```sh
go test -race -count=1 -v ./internal/jobqueue
```

[The dispatch test](queue_linux_test.go) exercises the following sequence
as an ordinary user, with a temporary private directory.

1. Choose one **already authorized** `Owner{ProjectID, EnvironmentID}`. Call
   `Init(ctx, newAbsoluteDirectory, owner, Limits{})` once. Keep the returned
   `*Queue` open for the session and defer `Close()`. Share the pointer, not
   copies of the handle. A second manager cannot open the same lab.
2. Call `Enqueue` with a `Request` containing an eight-character lowercase
   hex ID, `Deploy`, `Update` or `Rollback`, a canonical lowercase `.test`
   domain and a release name such as `20261213-040409-a12b3c4`. The release
   identifier follows the static selector grammar; the queue does not look
   it up or authorize its use. Reusing an ID is an error, not an upsert.
3. `Claim(ctx)` returns a process-local receipt and a display copy of the
   job. `ErrIdle` means **no runnable job**, not necessarily an empty queue.
   A second claimant cannot reserve the same work.
4. A caller modeling activation must first win
   `BeginActivation(ctx, receipt)`. This only closes the cancellation
   window. Report success with `Finish(ctx, receipt, Completed)`, or record
   `Failed` at any point while running. The first terminal outcome wins.
5. `Cancel(ctx, id)` immediately cancels a pending job. A running deploy or
   update stays running with `CancelRequested` until its claimant reports
   `Cancelled` or `Failed`. Cancellation and activation cannot both win.
   Running rollback, activating jobs and terminal jobs refuse cancellation.
6. `Get` and `List` return owner-scoped records. The newest timestamp comes
   first, then descending ID, independent of FIFO scheduling. Exact domain
   and status filters precede the limit (default 50, maximum 100). Instants
   use UTC microseconds. `Status.State()` maps pending to queued and completed
   to succeeded.
7. `Open(ctx, directory, owner)` starts a **new manager session**, not a
   read-only inspection. It atomically marks every pending or running job
   failed with `Interrupted=true`. It preserves terminal records and never
   replays work. There is no live external unit to reconnect to.

## Scope and guarantees

The reference is Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`:
[dispatch](../../src/noust/web/jobs.py),
[limits](../../src/noust/core/delivery.py),
[states](../../src/noust/core/delivery_queue.py) and
[history](../../src/noust/core/store.py). This is a separate typed store,
not a migration of that schema.

* FIFO uses admission order, not wall time. Two builds may run by default
  (1–16), never two for one domain. Skip a busy domain without passing an
  earlier rollback. Rollbacks wait for all running builds and run alone.
  The default 25 waiting build slots (1–1,000) exclude running builds and
  rollbacks. At 4,096 total records the lab refuses new jobs. It never
  silently prunes history. Use another lab for further tests.
* Unlike the upstream manager there is no coalescing, deferral for external
  locks, arbitrary task execution, progress reporting, logs, actors, live
  cancellation, retention service, auditing or authentication. One queue
  has one fixed project/environment. It does not coordinate other labs or
  processes touching an application. An ownership tuple is not proof of
  permission; the caller must enforce authorization.
* Use a new, local, non-shared directory under a 0700 parent owned by the
  ordinary caller. Root and setuid operation are refused. The directory
  must contain only the 0600 database and 0400 marker. No symlinks,
  hardlinked files, sidecars or extra entries. Each open checks the UID,
  directory and file identities, immutable limits, owner binding, SQLite
  application ID, version, exact catalogue, integrity and typed rows.
  The marker detects accidental swaps; it is **not** a secret or protection
  against a malicious process with the same UID.
* A nonblocking directory lock covers the session. Writes use one pinned
  SQLite connection, immediate transactions, full synchronization and
  conditional transitions. Context cancellation before commit rolls back;
  cancellation racing an already-started commit does not undo its result.
  On an I/O error inspect the ledger before retrying. A failure during
  initialization can leave a partial lab. A hot journal or other irregular
  file layout is refused, not automatically repaired. These tests inject
  transaction failures, not power loss. Never use a live database or
  production files.

The separate [paired job fixture](../staticjobs/README.md#paired-crash-recovery-fixture-opt-in)
has its own v2 brand and review workflow. Generic v1 `Open` does not
adopt it. Its manager reconciles one exact attempt against a matching
private release root before orphan handling. Like v1, it refuses a
SQLite hot journal instead of weakening the pinned file layout.
