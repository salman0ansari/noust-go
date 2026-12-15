# Guarded deployment fixture

`noust-deploy-fixture` is a standalone, Go-only offline command for Linux
with CGO. It stages and selects **built-in static samples** in an
isolated NJQ5/NRP5 queue/workspace, so the timed deployment behavior can
be exercised without a server. It does not change the `noust-go` command
or any existing aliases, and does not connect to any service, listen on a
socket, shell out, open a real inventory, or deploy anything to a host.

## Run and inspect

With the module dependencies already available and an ordinary account:

```sh
parent=$(mktemp -d /tmp/noust-demo-parent.XXXXXX)
bin="$parent/noust-deploy-fixture"
root="$parent/noust-deploy-fixture-sample"
go build -o "$bin" ./cmd/noust-deploy-fixture

"$bin" run --root "$root" --input - \
  < cmd/noust-deploy-fixture/testdata/rehearsal.json
"$bin" inspect --root "$root" --at 2026-12-15T12:02:00Z
```

The example selects alpha, refuses a beta review at a freeze boundary,
selects beta at the exclusive end, rejects an old approval after a whole
window elapsed, cancels a job at claim when another window begins, then
selects alpha again. Scope and tie-break observations match the pinned
Python reference. The stale-review retirement rule is an explicit
additional Go fixture rule, not a claim of upstream queue parity.

The input is one exact v1 JSON document on stdin (32 KiB, at most
32 windows and 12 steps, no unknown or duplicated keys, no arbitrary
filesystem or network inputs). Specify a complete window list, the
primary automatic rollout state `enabled` or `paused`, and only built-in
`alpha`/`beta`. The single app is `deployment.fixture.test`; a server
window covers that lab only. Supply ordered UTC `Z` timestamps with at
most microsecond precision. An explicit `ends_at: null` has no scheduled
end. The input clock governs policy; release IDs and terminal bookkeeping
may still carry fixture wall-clock values.

Each step has separate review, admission and run instants. The command
acts only on verified built-in tree and index fingerprints. A refusal is
an observed result, not a reason to retry. JSON distinguishes selected
proofs, refused steps, and job history. Inspection evaluates **the
currently stored policy** at an explicit observation time and shows the
currently verified artifact, not a historical selection as of that time.

## Root and recovery boundary

`run` requires a nonexisting `noust-deploy-fixture-NAME` below an owned
0700 parent in `/tmp`. It never overwrites or adopts an existing root,
follows a root symlink, reuses a partial initialization, or opens a
nested fixture. The outer seal binds the named root inode and a fresh
lineage; both inner stores take the same captured parent identity and
the workspace binds the exact sealed queue. The built-in source pins
are compared before publishing a stage. This resists accidental mixups,
not a malicious filesystem owner.

`inspect` does not advance the trusted guard clock or change data.
An interrupted/inconsistent fixture yields exit 3 without reporting an
unverified current selection. Explicitly run:

```sh
"$bin" recover --root "$root" --at 2026-12-15T12:02:00Z
```

Recovery only reconciles recorded evidence or retires an orphan. It does
not evaluate a fresh approval, sample the guard clock, or restart an
old run. Its timestamp is only for read-back. Repeating recovery after
successful settlement is safe. A conflicting identity or unreconciled
journal is refused, never repaired by ad hoc deletion. The command
provides no cleanup or migration operation for existing directories.

Exit statuses: 0 for a clean result (including expected timed refusals),
1 for command/fixture or output error, 2 for invalid invocation/input,
3 when clean observation was refused due to unresolved/inconsistent
evidence.

## Remaining Go deployment scope

The CLI does not connect the separate NJQ6 schedule-management fixture
to a live worker. Real authorization and events, schedule/rollout
persistence into live inventory, checkout and build artifacts,
multi-app controllers, migrations, trusted machine/role lifecycle,
rollback authorization, production listeners, and performance/parity
remain unverified or unported. Do not use this as the production
deployer or as evidence of a complete Python replacement.

## Verification

```sh
go test -race -count=1 ./cmd/noust-deploy-fixture ./internal/jobqueue ./internal/release ./internal/staticjobs
go vet -race ./cmd/noust-deploy-fixture ./internal/jobqueue ./internal/release ./internal/staticjobs
```

To regenerate the policy-only goldens, export the three exact pinned
sources listed in [deployguard](../../internal/deployguard/README.md)
into an unmanaged private directory, then run:

```sh
python3 -ISB cmd/noust-deploy-fixture/testdata/oracle.py "$PINNED_DIR" |
  cmp - cmd/noust-deploy-fixture/testdata/guard-golden.json
```
