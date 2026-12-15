# Offline deploy-freeze preview

The freeze-enabled Go coordinator serves **one synthetic static site per
private fixture**. It can stage a local sample artifact and select it after
two explicit test-operator decisions: admission and activation approval.
It does not configure a server, run a build, start a listener, accept HTTP
requests, or attach to an existing installation.

The executable preview uses new NJQ4 and NRP4 formats. Both roots must be
fresh siblings beneath a private unmanaged parent in `/tmp`. The old v1/v2,
identity-only and policy-only formats are independent and not imported.
Local sample sources must be separate from both roots. This is a trusted
owner fixture, not a security boundary against that filesystem owner.

## What a hold changes

- A checked stage receipt is bound to the open policy revision and the live
  coordinator. Admission, claim, and activation reservation check the
  same revision inside their respective ledger transactions.
- A hold cancels pending deploy/update jobs and marks claimed jobs for
  cancellation before their activation reservation. It does not change the
  bytes of the currently selected release. A lift permits new reviews,
  not reuse of old receipts, approvals, or canceled jobs.
- If activation reserved the slot first, the hold is refused until that
  slot is cleared, including after the result is recorded and before the
  workspace acknowledgement is fully settled. Inspect and submit a new
  explicit policy request afterward; never replay a switch.
- Clean open refuses unfinished work. Explicit recovery reconciles paired
  local evidence or retires orphaned jobs without starting them. An
  ambiguous write requires inspection; another attempt is not proof.

The policy is an immediate per-fixture hold with a typed reason. This preview
does not implement scheduled windows, server-wide holds, role checks,
overrides, an audit feed, previews, or explicit rollback. Existing v2
rollback behavior is unchanged. No HTTP, CLI, or production Python parity is
claimed.

## Process-interruption test

On Linux with CGO enabled, run as an ordinary user:

```sh
go test -race -run '^TestFreezeCrashProcessRecovery$' ./internal/staticjobs
```

The test uses only disposable local sample sites and children of the test
binary. It checks that a committed hold survives worker death, an unaccepted
switch recovers the old release, and an accepted switch keeps the new
release. Recovery never replays the old approval. This is not a power-loss,
machine restart, or live-deployment test.
