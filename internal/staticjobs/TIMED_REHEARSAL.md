# Scheduled deployment rehearsal (NJQ5 + NRP5, Linux with CGO)

This opt-in internal coordinator operates only on fresh private fixture
siblings in `/tmp`, one synthetic `.test` site and one trusted trigger lane
at a time. It adds a full static **fixture** transition, not a deployment
service, authorization framework, or migration. The separate offline
[noust-deploy-fixture](../../cmd/noust-deploy-fixture/README.md) CLI uses
only fixed sample bytes. No runtime worker, web route, host command,
service, network input, or real site uses this profile. Existing
queue/workspace formats are unchanged.

## Identity and execution

1. `InitTimed` validates the complete [timed queue snapshot](../jobqueue/TIMED_FIXTURE.md),
   derives the new peer's identity, and releases that seed lease. It then
   holds the NJQ5 ledger while sealing the exact NRP5 workspace. The distinct
   NRP5 marker and key domain separate pair, artifact and journal evidence.
   Refused/partial init is never adopted. A clean `OpenTimed` always acquires
   ledger before peer, retains both, and refuses unresolved work.
2. `Stage` pins and verifies a detached sample directory in an unserved
   workspace copy. It can do that during a hold: no guard permission,
   approval, admission, serving or selection follows from staging. A
   receipt stays tied to the specific live session.
3. `Review` binds the exact request, original policy revision, previous
   selection and both tree/index fingerprints, and obtains the first timed
   guard decision for that transition. Each review has a separate random
   identity, even if it has the same bytes, job ID and clock reading as
   another. Operator admission and execution decisions name that exact
   intent. Neither uses mutable source files or chooses the lane.
4. `Submit` re-verifies all pins and checks the guard in the enqueue
   transaction. `Run` checks the exact approval, then the claim and new
   activation reservation each have a guard check in their own ledger
   transaction. After claim, actual peer bytes and both reviewed fingerprint
   pairs are verified again. A passed freeze window invalidates prior intent
   even if missed between checks. An automatic pause and resume likewise do
   not revive previous approvals. Manual and preview exemptions follow the
   persisted lane; the separate emergency manual hold still applies.
5. The last timed check linearizes at the **durable activation reservation**,
   not a later filesystem rename. A competing explicit hold/pause cannot
   cross an unresolved reservation, even one already acknowledged on disk.
   A natural window may begin after a reservation, but that is not another
   activation decision. Before the barrier, a confirmed denial retires the
   exact job. An uncertain commit stops the session: inspect and reconcile,
   don't retry a claim or a switch.

## Reconciliation

`RecoverTimed` returns no live handle. It accepts only the exact paired
slot and authenticated journal evidence, or retires a known orphan. An
unaccepted pointer is restored; a verified accepted switch is recorded as
completed. A conflicting or missing peer is not repaired. It records a
terminal job before acknowledging the filesystem journal, then clears the
slot. An already acknowledged slot is verified, never replayed. Recovery
does not sample the guard clock, copy a new artifact, create a review, claim
work or start a new switch. Only a separate clean open can start new work.

## Verification

```sh
go test -race -count=1 ./internal/jobqueue ./internal/release ./internal/staticjobs ./internal/deployguard ./internal/freezeschedule
go vet -race ./internal/jobqueue ./internal/release ./internal/staticjobs ./internal/deployguard ./internal/freezeschedule
```

The timed coordinator tests check independently pinned artifacts, a skipped
freeze window, refusal at claim and at reservation, the race boundary,
lane/profile and peer isolation, approval freshness and real test-process
interruptions before the slot, after the slot, after tentative rename, after
acceptance, and after acknowledgement. They do not simulate power failure
or establish behavior on a deployment host. Production policy ingestion,
multiple simultaneously coordinated lanes, authorized rollback/override,
live lifecycle/HTTP integration and whole-backend parity are out of scope.
