# Scheduled hold and pause gates (NJQ5, Linux with CGO)

This is a fresh **synthetic queue**, not a deployment service. It opens
only a dedicated, owner-private ledger below an unmanaged sample parent
in `/tmp`. It does not select or write releases, import a live database,
consume a webhook, or provide a CLI. NJQ1–4 and the existing NRP4
coordinator are independent. There is no upgrade path. A separately
versioned [NRP5 coordinator rehearsal](../staticjobs/TIMED_REHEARSAL.md)
uses this queue on synthetic pairs only. [NJQ6 management](MANAGED_SCHEDULE.md)
is a separate queue-only fixture with no activation capability.

## Trust and time

- The fixture owner initializes one `.test` app and one trigger class
  using `InitTimedPaired`. It supplies a typed deployment target and
  preview parent, rollout state, and a complete schedule of up to 256
  rows. An empty slice is intentional; a missing slice is invalid.
  Neither the request nor the claim can switch to manual or preview.
- The snapshot is serialized by value and integrity-bound to this
  owner/ledger and pair. It is not authenticated against its filesystem
  owner. Lost, noncanonical, or inconsistent metadata blocks decisions,
  including for a preview. A null freeze domain means server scope for
  this app, not enforcement across independent ledgers.
- The trusted, non-reentrant guard clock is injected once per handle.
  It must return a positive, post-epoch timestamp through UTC year 9999.
  A zero time indicates unavailability. Guard checks sample UTC
  microseconds under the same immediate SQLite transaction as the
  transition. Committed samples, including policy denials, advance a
  durable clock floor; a regressed sample fails closed. This is not a
  continuously observed clock. Reconciliation and manual cancellation
  keep the independent wall-clock timestamps used by the other profiles.

## Native path

1. A trusted coordinator still owes authorization and artifact checks.
   `FreezeStatus` describes the **manual** hold and current revision,
   not clearance. `ReviewTimed` binds the exact request and time to the
   open revision and this live handle. No rollback or override path exists.
2. `EnqueueTimed` rechecks the review; an epoch alone is insufficient.
   `ClaimReviewed` and `BeginPairedReviewed` evaluate the persisted
   snapshot again at claim and before a **new** reservation. These checks
   use the pinned Python guard semantics: a freeze covers manual and
   automatic changes; a pause covers only automatic changes; previews
   are exempt from both. The existing explicit emergency hold remains
   independent and applies to the entire fixture.
3. A freeze includes its start and excludes its end. As an additional
   queue safety rule, even a complete applicable interval passing between
   checks invalidates the earlier intent. Previously lifted, zero-width
   and unrelated rows do not. A denial cancels pending work or marks
   a claimed job for cancellation before the barrier. The refusal and
   retirement commit together; an uncertain result requires inspection,
   never an automatic retry.
4. A previously reserved switch is evidence, not a new decision. A newly
   active window cannot rewrite that evidence. An interrupted open is
   reconciliation-only: settle the recorded slot against its peer,
   clear it, retire orphans explicitly and reopen cleanly. No prior
   receipt authorizes a new attempt.

## Changing the automatic pause

Only an automatic, non-preview fixture accepts `ChangeTimedRollout`. Its
caller must be the trusted policy owner, not the submitter. The current
revision must match and a manual hold or unresolved slot refuses the
edit. A pause is not a freeze: it cancels pending automatic jobs and
marks unreserved running ones for cancellation in **this lane only**.
Manual and preview lanes reject this mutation. A changed rollout advances
the shared revision by two (preserving manual hold parity); even a pause
followed by a resume between two checks invalidates the old intent. The
schedule, target, trigger and preview parent cannot be edited.

Use `TimedStatus` for a single-transaction view of the durable manual hold,
shared revision, rollout state and lane, including after an uncertain
commit. It does not sample time or report a deployment is safe.

## Scope and verification

| Workflow | What this fixture proves |
| --- | --- |
| Queue policy | Timed review, admission, claim, reservation, and automatic pause/resume under the existing queue transaction and lease |
| Compatibility | 64 pinned Python outcome samples at the guard boundary; the queue-only retirement rule is separate |
| Recovery | No automatic replay, no fresh action on an interrupted handle, no decision from an unconfirmed commit |
| Not covered | Trusted production ingestion, schedule editing, live worker/peer integration, role checks, overrides, API, and performance |

From the repository root, as a non-root user:

```sh
go test -race -count=1 ./internal/jobqueue
go test -race -count=1 -run '^TestFreezeSession' ./internal/staticjobs
go vet -race ./internal/jobqueue ./internal/staticjobs
```
