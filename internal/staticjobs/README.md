# One reviewed static job (Linux, cgo)

This package joins the [private ledger](../jobqueue/README.md) to a
[disposable static workspace](../release/README.md). It processes one
explicitly approved local action. No daemon, listener, runner, shell,
source checkout, application database, public deployment or authentication
is involved. The caller is a trusted synthetic test operator. Never
construct a fixture or approval from a request, manifest or history row.

## Reproduce

As an ordinary Linux user with cgo and the project's dependencies:

```sh
go test -mod=readonly -race -count=1 -v ./internal/staticjobs
```

[The handoff test](session_linux_test.go) selects exactly `first`, selects
`second`, then returns to the first actual release ID. It checks both
ledger state and selected bytes. [Interruption tests](recovery_linux_test.go)
stop between individual operations without starting any external process.

1. Initialize a dedicated ledger with `jobqueue.Init`, then close it.
   Initialize a sibling `release.PrivateWorkspace` with `Init`. Use an
   owned 0700 parent, a trusted local filesystem, and an independent source
   directory. One fixture means **one owner, one .test domain, one root,
   one ledger**. Do not share it with another manager or mix workflows.
2. `Open` takes the queue's exclusive session lock. It **recovers the whole
   ledger**, not just the named domain. Use an existing, authorized fixture
   only. The ledger checks the project/environment tuple and operating-system
   owner. The domain-to-root assignment is trusted caller configuration,
   not a durable account binding. A different domain cannot read or cancel
   a row through this session.
3. After independent content review, call `Plan` and `StageReviewed` on
   the private workspace. `Submit` requires a matching approved `Admission`
   and that actual stage receipt. It records a deploy if there is no
   current selection, otherwise an update. It does not select the stage.
   Only one outstanding review is admitted. The sealed stage, paths and
   hashes are not serialized into the ledger.
4. Recheck the operator's authority. `Run` requires a new positive
   `Approval` naming the exact owner, job request, expected current and
   independently checked tree SHA-256. A denial leaves the job unclaimed.
   Retire it with `Cancel`, or supply a fresh complete decision. The two
   decisions model checks by the caller; neither is a credential. There
   is no live account lookup or mid-call revocation feed.
5. The session owns the claim. It checks the submitted identity, receipt,
   inventory and stage contents again before `BeginActivation`. A running
   deploy/update cancellation wins only before that barrier. A running
   rollback cannot be cancelled through the ledger. Context interruption
   before a claim changes no state. After a claim it requests cancellation
   for an eligible build; an interrupted rollback or post-barrier error is
   a failure. A successful switch is not undone by a later cancellation.
6. `ActivateReviewed` revalidates the stage under the switch lock. Edits
   to the original source do not replace the staged copy. `SubmitRollback`
   accepts only an explicitly older target and current base with successful
   proofs from this session. Rollback checks the base again; the workspace
   verifies both trees and the prior served receipt under the switch lock.
   The completion proof must match the target, previous ID and both hashes.

## When to stop and inspect

The filesystem switch and SQLite completion are **not one transaction**.
Only final reporting uses a detached context, bounded to five seconds.
If the switch succeeded but the ledger could not confirm completion,
`Outcome.Proof` preserves the observed switch. The session returns
`ErrReconcile` and refuses further submissions and runs. Inspect both stores;
do not infer the active selection from a ledger status or retry blindly.

Closing a session discards reviews and successful rollback proofs. A new
exclusive ledger open marks pending and running rows failed/interrupted.
That includes an interruption **after** a successful switch but **before**
reporting it. The workspace can still select that release. No work is
automatically replayed. Job IDs remain unique in the ledger; the additional
guard against reusing a cancelled stage is session-local. The tests model
manager interruption and failed reporting, not power-loss durability,
malicious same-UID changes or cross-store crash recovery.

## Paired crash-recovery fixture (opt in)

`InitPaired` creates a new branded ledger and a new branded sibling release
root under one owned 0700 parent. It never uses an existing lab or upgrades
a v1 root. `OpenPaired` is the only manager entry point for the pair.
Use the returned session's `Plan`, `StageReviewed`, `Inspect` and
`VerifiedIndex` methods; the standalone release CLI and v1 queue cannot
adopt either root. A partial initialization requires a different disposable
fixture, not editing a brand file.

A paired attempt stores one fresh nonce and the verified job sequence,
request, previous ID, original target receipt state and tree/index pins
in the same SQLite transaction that closes cancellation. The release
journal authenticates that attempt's tag. Historical served receipts alone
cannot reconcile a newer attempt. The manager always takes the queue
lease before the release lease and keeps both through the following order:

1. Revalidate the reviewed release and the immutable job before switching.
2. If a prepared attempt was interrupted, restore the pinned old selection
   (or no selection on first activation). If an accepted attempt was
   interrupted, reverify its selected target and sync the receipt. An
   untouched selection without a frame can prove only non-completion.
3. Persist the exact terminal verdict and keep the journal until that
   commit is known. Acknowledge and sync the journal removal, then retire
   the SQLite slot. Either cleanup can be repeated without changing the
   stored terminal outcome or running another switch.

An ambiguous or conflicting attempt does not authorize any replay,
selection guess or replacement terminal status. Fresh opens forget
original approvals and rollback reviews. A late error can return
`ErrReconcile`; do not use a fresh approval to guess what it did.
This is not atomic storage between SQLite and the filesystem. It covers
the declared process restart boundaries, not arbitrary power loss,
hot SQLite journals, torn initial drafts, same-user tampering, mixed
workflows or restored snapshots. Keep both roots private and disposable.

### Protected identity fixture (inert, internal only)

The protected-format rehearsal creates an entirely new empty pair under an
owner-private parent in `/tmp`. It has no CLI selector, job/attempt table,
mutable queue, release lease, activation or recovery. Validation is read-only
and returns only the initial open revision 1 for the matching synthetic
`.test` owner, ledger and release workspace. It refuses stray entries,
unfinished initialization and incompatible peers without repairing them.

The old reserved marker **names** still fence nested fixtures in older builds.
Their **contents** are intentionally incompatible: an NJQ3 identity-only queue
marker, SQLite application ID NJQ3/user version 3 and strict dormant catalogue;
an NRP3 identity-only workspace marker and separate paired seal. These are
trusted owner-local synthetic roots, not a sandbox against direct owner edits
or a database format to migrate, adopt or run. A future executable profile
must use its own format and cannot adopt these identity-only roots. Previous
v1/v2 wire, markers and release selection behavior are unchanged.
