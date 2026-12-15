# Guarded rehearsal with reviewed static output

`noust-artifact-fixture` takes the Go build and reuse review into the
existing timed queue and release selector. It is a **new disposable,
offline Linux fixture**, not a Noust deployment command. There is no
listener, hosting, runtime process, migration, production state or
network. The selector's static index check is in-process only.

## Review once, act explicitly

Use the [static preparation workflow](../noust-static-prepare/README.md)
to produce a private bundle and a **stageable** reuse review for each
sample. Provide both review digests. The separate prior
`noust-static-stage-*` roots are intentionally non-serving and never
adopted by this command.

Choose an absent `noust-artifact-fixture-NAME` path beneath a private
owned 0700 parent under `/tmp`. Use the same bounded exercise for
`plan` and `run`:

```json
{
  "schema": "noust-artifact-fixture/v1",
  "start": "2026-12-15T10:00:00Z",
  "rollout": "enabled",
  "server_freeze": null,
  "steps": [
    {
      "fixture": "/tmp/PRIVATE/noust-static-reuse-demo",
      "bundle": "/tmp/PRIVATE/noust-static-artifact-demo",
      "build_review_sha256": "BUILD_REVIEW_SHA256",
      "reuse_review_sha256": "REUSE_REVIEW_SHA256",
      "review_at": "2026-12-15T10:00:01Z",
      "submit_at": "2026-12-15T10:00:02Z",
      "run_at": "2026-12-15T10:00:03Z"
    }
  ]
}
```

```sh
noust-artifact-fixture plan --root "$new" --input - < exercise.json
# Review the output and copy its plan_sha256 to PLAN.
noust-artifact-fixture run --root "$new" --input - --expect "$PLAN" \
  --admit --rehearse-selection < exercise.json
noust-artifact-fixture inspect --root "$new" --at 2026-12-15T10:00:04Z
# After a recorded interruption:
noust-artifact-fixture recover --root "$new" --at 2026-12-15T10:00:04Z
```

Use the documented exact fields and order (normal JSON whitespace is
fine), explicit chronological UTC times with at most six fractional
digits, and one or two distinct reviewed payloads (512 KiB each).
Input is limited to 24 KiB. An optional server freeze is
`{"starts_at":"...Z","ends_at":null}` or has a finite UTC end. Only
the automatic synthetic .test policy lane is used. A refusal stops the
exercise rather than giving a later step a different predecessor. Job
and release bookkeeping timestamps are ordinary store metadata, not
policy inputs.

## What the fixture proves

The dry run creates nothing. The actual run recomputes the artifact
and reuse reviews and compares the whole plan, including its private
destination scope. A pinned capture preserves the exact reviewed bytes.
The locks stay in order: outer fixture, ledger, then release workspace.
The existing coordinator validates the staged tree/index, returns a
fresh nonce-bound intent for that exact predecessor and target, and
rechecks the guard at admission, claim and the activation barrier.
Neither the content hash nor the saved plan can approve any action on its
own. Both explicit switches apply only to this invocation; an existing
fixture cannot be run again.

Inspect/recover check the sealed plan and its matching paired lineage.
Before recovery or orphan retirement, the adapter checks the actual
job IDs, historical staged artifact bytes and reserved switch pins
against the plan under both leases. It never reopens source bundles,
restores approval, samples a fresh guard clock or starts a new selection.
Only the recorded attempt can settle: an interrupted unaccepted switch
can return to the exact predecessor; an already accepted artifact can
finish settlement. An inconsistent fixture stays untouched. Recovery
is idempotent. The observation timestamp is read-only.

This is tested synthetic lifecycle behavior over exact prepared static
bytes, not publisher authentication, an installed runtime, production
deploy/rollback or full Python or performance parity.
