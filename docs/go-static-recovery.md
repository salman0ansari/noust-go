# Rehearse a static recovery end to end

This **conformance test**, not a host command, starts with two known sets
of bytes. It exercises a native Go archive writer and reader, the real
local filesystem switch, SQLite queue transactions and a new manager
session. All inputs are synthetic. The entire test uses disposable
directories; it requires no account, production configuration or running
Noust installation.

## Run it

Use the [Go build prerequisites](GO.md#build-and-verify) as an ordinary
user. The integrated test requires Linux amd64 or arm64, CGO, local
private directories under `/tmp`, procfs, directory sync, advisory locks,
atomic no-replace rename and loopback. Do not use root.

```sh
TMPDIR=/tmp go test -mod=readonly -race -count=1 -v \
  -run '^TestStaticRecovery$' ./cmd/noust-go
```

Look for **`--- PASS: TestStaticRecovery`**. A skipped test does not
establish this result. Reproduce individual failure and contention cases:

```sh
TMPDIR=/tmp go test -mod=readonly -race -count=1 \
  ./internal/accesssnapshot ./internal/backupgo ./internal/jobqueue \
  ./internal/release ./internal/staticjobs
```

## Expected trace

| Event | Durable status | Private content |
| --- | --- | --- |
| Deploy verified stage A | completed | `first` |
| Update to verified stage B | completed | `second` |
| Roll back to A by its previous receipt | completed | `first` |
| Cancel a waiting update | cancelled | `first` |
| Close with one pending update and reopen | failed, interrupted | `first` |

After each successful selection and after reopening, a **test-only**,
authenticated loopback GET verifies the exact five or six bytes and their
index hash. The test also refuses anonymous reads, wrong hosts, non-GET
requests and other paths. It never exposes an arbitrary staged tree.

## What the test proves

1. A fixed [manifest preview](go-manifest.md) describes one hypothetical
   static app. It never supplies a build instruction, credential, target
   path or authorization. No URL is fetched.
2. The test builds a marked, closed, digest-pinned synthetic SQLite input
   from [fixture SQL](../internal/accesssnapshot/testdata). The fixture
   provides the actor and the expected `.test` application, project and
   environment. [Scoped permission facts](../internal/accesssnapshot)
   are reloaded separately for admission and activation. A viewer cannot
   enqueue. A disabled actor cannot claim a queued operation even with
   the right target. A scope or input digest mismatch also denies.
3. [Portable backup streams](../internal/backupgo/README.md) carry the
   restricted **unsigned** Noust 2.0.0 static profile. The test separately
   hashes the compressed bytes, checks the expected domain and backup ID,
   and compares the extracted tree against independent, fixed release
   digests. A wrong pin leaves nothing behind. A [fresh output directory](../internal/backupgo/STAGING.md)
   cannot be overwritten, even by a second valid request.
4. After a separate private review, `StageReviewed` copies the exact
   artifact under an exclusive lock and returns its **actual stage ID**.
   A plan's forecast is never queued. The receipt binds that ID, the
   current selection, sealed inventory, tree and index digests. An
   unselected stage is not a valid rollback target.
5. The [bridge](../internal/staticjobs) permits one outstanding operation
   on a fixed private workspace and sibling [job ledger](../internal/jobqueue/README.md).
   It rechecks the approved request, owner, current selection and digest,
   then uses the queue's cancellation barrier. Selection verifies the
   artifact again under the workspace lock. Rollback needs a successful
   older receipt from this session, not merely a history row.
6. Reopening the ledger preserves completed and cancelled jobs and fails
   unfinished work. No path, receipt, approval or executable instruction
   is replayed.

The filesystem and SQLite do **not** share a transaction. A switch can
succeed while recording completion fails. A reconciliation error requires
inspection of both stores, never an automatic retry. A digest proves a
match to expected bytes, not publisher identity. These labs assume trusted,
exclusive control by the owner, not hostile same-user or privileged writers.

This is not live authentication, an automatic scheduler, a general backup
restore, a web mutation, or a production deployment. For a manual private
workflow, see the [local static handoff](go-static-handoff.md). The existing
[cutover gate](go-cutover.md) still blocks replacing Python.
