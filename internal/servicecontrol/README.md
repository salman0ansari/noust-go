# Service lifecycle model

This package models one **synthetic**, already authorized application
service. The service is identified by positive numeric IDs and a canonical
`.test` domain. There is no service discovery, host adapter, unit content,
process, database, network, credential, CLI or endpoint. The script is a
value containing inert replies, not a callback. Neither a saved service
record nor this package grants permission.

## Use and scope

1. Bind a `Controller` to the trusted team, project, environment, app and
   service IDs, domain and generation. The initial `Record` is optional
   bookkeeping, independent of the application baseline.
2. Obtain a fresh trusted `Decision` with the exact target, generation,
   positive actor ID and increasing request sequence. Use `ServerRead`
   for inspection and `AppsOperate` for the five lifecycle operations.
   `Prepare` reserves one single-use ticket. No activity occurs yet.
3. Recheck the decision, then `Resolve` with the same subject and fresh
   typed replies. Revocation, cancellation and invalid replies consume
   the reservation. `Cancel` can discard it before resolution. Copies
   share the reservation lock. Caller cancellation is checked before the
   atomic simulation, not partway through a host operation.
4. Always check the error **and** outcome. `Confirmed` means the scripted
   effect was accepted, not that anything is currently running. Only
   `Inspect` populates the observed status; `Record` never substitutes for
   a probe. Use the returned generation for a fresh decision after an
   attempted action. There is no retry loop.

## Manager semantics and intentional differences

Reference: Python tree at `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`,
`src/noust/managers/service_manager.py` (manager rules, not web routing).

| Manager path | Ordered behavior |
| --- | --- |
| Ownership, 1442–1501 | Check existence first. Missing stop/disable are successful no-ops; missing start/restart/enable refuse. Inspection still probes an absent service. Foreign, shadowed, reserved and adopted targets are refused. The latter is stricter than the manager's limited adoption exception. |
| Status, 2054–2113 | Probe activity, boot, details, then schedule. Only the exact active and enabled states turn on their respective flags. Details do not override them. A failed details read leaves no properties; an incomplete result cannot clear uncertainty. Process IDs, output, resource use and timestamps are intentionally absent. |
| Start/restart, 2979–3102 | Check the start gate before clearing the failure counter. A held gate stops there. A negative clear is noted but does not veto the action. A negative action records nothing. An accepted action records active. Only restart then refreshes an existing app baseline, even after a failed metadata write. |
| Stop, 3030–3053 | After an actual reply, attempt to record inactive **even when the reply is negative**. |
| Boot policy, 3149–3221 | After an actual reply, look up the saved row, then attempt a flag write only if present. This also happens on a negative reply. Boot policy is independent of activity. |

The stop/enable/disable metadata quirk can leave the record inconsistent
with the next observation. The Python web helper
`src/noust/web/api/services.py:709–742` ignores these returned booleans
and reports success after a normal return. **This model does not.**
All five negative action replies yield `Refused` and `ErrNegative`.
Best-effort metadata failures cannot turn either verdict into the other.
The manager has no inverse transaction here; the model does not invent
a rollback. Restart refreshes only the five flagged baseline areas from
`src/noust/deployers/pending_changes.py:347–366,442–465`, leaving build,
container, Compose, persistent paths, health and hooks pending.

A lost clear or action reply is an explicit conservative extension.
It yields `Uncertain` and `ErrUncertain`, advances the generation, preserves
the previous bookkeeping and blocks new mutations. A fresh authorized
inspection of the owned target must report known activity, boot and phase,
with successful details agreeing on activity, to leave that barrier.
The inspection advances the generation again. It does not replay the old
request or prove what happened. These safeguards last only for the
controller's lifetime; this is not durable interruption recovery.

## Verification

```sh
go test -mod=readonly -race -shuffle=on -count=5 ./internal/servicecontrol
```

[Direct tests](controller_test.go) cover the failure cases, cancellation,
revocation, replay, independent observations and concurrent resolution.
[The projection test](reference_test.go) pins the SHA-256 of **3,232**
ordered numeric rows. Its two loops specify field order, enumeration and
trace encoding. The reference was generated separately from the exact
Python manager methods, replacing external calls with inert event replies
before evaluation. Ownership facts, start gate, observations, metadata
store and baseline refresh were synthetic. The comparison covers:

* 2,560 mutation rows: five actions × four ownership/existence cases ×
  two gate, clear, action and record-presence values each × eight metadata
  fault combinations.
* 672 inspection rows: four ownership/existence cases × seven activity
  values × six boot values × two details and timer values each.

The pinned projection covers manager ordering, outcome, saved fields,
faults and the reduced status projection only. It does not cover web
success envelopes, live probes, arbitrary unit resolution, account
authentication or the Go-only uncertainty barrier. Tests need no Python.
