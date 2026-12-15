# Managed deployment freeze fixture (NJQ6, Linux with CGO)

This is an isolated, **queue-only** rehearsal. `InitScheduleFixture`
creates a new owner-private root below an unmanaged private parent in
`/tmp`. It has one synthetic `.test` app, and "server" means only the
server scope in that fixture. NJQ6 has its own ledger marker/header,
digest namespace, and synthetic non-peer identity. It cannot adopt
earlier ledgers, accept an existing calendar, open a release workspace,
reserve an activation, or select an artifact. No runtime, CLI, worker,
route, service, real account, or production DB uses it.

## Changes with history

`Edit` takes the expected policy revision and a typed
[calendar change](../freezeschedule/README.md). Creation checks the known
app or explicit server scope, a trimmed 1–300-code-point reason,
explicit/start-now time, and valid end/time span, including the 90-day
cap. Lift marks only active or scheduled rows, retaining their original
metadata and adding lift time and actor. There is no physical delete.
Same-scope replacement is an atomic composition: mark the original row
lifted and give the new freeze a new ID. It is not an upstream endpoint.

The one canonical calendar in the SQLite ledger contains the history
and is the authoritative source for the timed gate's projection. A
trusted injected clock is sampled under the same transaction. A changed
edit writes the calendar and clock floor, advances the shared epoch by
two, retires old pending admissions, and marks pre-barrier running jobs
for cancellation atomically. No-op, invalid and stale edits leave the
epoch, history, and jobs unchanged. Unknown commit/ledger results
disable further edits on that handle; close and inspect, don't replay.
An interrupted fixture with test-injected job rows is inspect-only;
there is no public recovery/activation API in this profile.

Inspection shows history, current visible rows and the active
latest-end/app/highest-ID choice at an explicit observational time.
Inspection does not sample or advance the trusted policy clock. Fixture
history is bounded to 32 retained rows (stored actor labels at most 64
bytes), with room to lift without dropping history. Revision exhaustion
still leaves enough distinct-scope lifts to clear outstanding holds.
The lab fixes the primary/automatic/enabled lane; it does not provide
rollout changes, manual emergency hold edits, or cross-app operations.

## Verification and limits

```sh
go test -race -count=1 ./internal/jobqueue ./internal/freezeschedule ./internal/deployguard
go test -race -count=1 -run '^TestTimedSessionPinnedDeployAndUpdate$' ./internal/staticjobs
go vet -race ./internal/jobqueue ./internal/freezeschedule ./internal/deployguard ./internal/staticjobs
```

Focused tests exercise UTC normalization, exact scopes/ties and retained
creation/lift/replacement, competing editors, a racing admission, denied
SQLite commit with no partial history/retirement, corrupted evidence
refusal, format isolation, and capacity and revision headroom. The
separate detached Python oracle uses fake time and in-memory SQLite.
No network or real policy data is involved. This does not establish
production authentication/audit, app deletion, cross-app scope, live
workspaces, or full backend parity.
