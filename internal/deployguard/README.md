# Detached deployment hold decisions

This package ports the typed decision of Python Noust 4.3.0
`src/noust/core/deploy_guard.py:gate_for` at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. Given a caller-provided clock
and detached records, it reports `open`, `frozen`, or `paused`.

- A recorded preview parent bypasses freeze and pause evaluation.
- For other apps, the overlapping freeze selected by `freezeschedule`
  outranks a pause for both automatic and manual deploys.
- Only automatic deploys are held by a pause. A pause can have no recorded
  actor; an empty actor and a missing actor remain distinct.
- A missing app record is not a preview and does not exempt a target from a
  server freeze. An `open` result does not establish that the app exists.
- A nil freeze snapshot is not an empty snapshot. A malformed non-preview
  snapshot yields an error, not `open`. A complete snapshot with no rows
  is an explicitly nonnil empty slice.

This is **not a production gate**. It does not discover apps, authenticate
users, validate the source or atomicity of a snapshot, or read/write a store.
It does not grant manual override, dispatch jobs, enforce timed holds, audit,
handle rollback, or reproduce human-facing text. Live admission and execution
must independently establish identity, trust and a current durable policy.
Python runs only when regenerating development fixtures; the package has no
Python runtime dependency.

Regenerate the pinned sample decisions from a checkout containing the exact
upstream objects (use a private directory for the original source copies):

```sh
pin=7dc982b8e1c8e5a472e2a0d538187e491637cc4e
for file in deploy_guard deploy_freeze app_rollout_store; do
  git -C "$PINNED_REPO" show "$pin:src/noust/core/$file.py" > "$PRIVATE_DIR/$file.py" || exit 1
done
python3 -ISB internal/deployguard/testdata/oracle.py "$PRIVATE_DIR" \
  | cmp - internal/deployguard/testdata/cases.json
go test -race ./internal/deployguard ./internal/freezeschedule
go vet ./internal/deployguard ./internal/freezeschedule
```
