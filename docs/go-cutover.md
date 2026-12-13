# Go replacement: conformance and cutover

The Python 4.3.0 implementation on `main` is the reference and stays
in place during the Go port. The Go snapshot viewer and experimental
control-plane components are not a production replacement.

## Measure what is actually ported

From the repository root, using the pinned Go toolchain:

```sh
go run ./cmd/noust-portcheck
go run ./cmd/noust-portcheck --require-full
```

The first command reconciles the original `panel/openapi.json`, the
restricted Go `internal/contract/openapi.json` and the coverage ledger.
It fails if an operation is absent, duplicated in the ledger, assigned
inconsistent modes, or exposed despite being marked unsupported. It
counts the version mount once, not twice.

The second command also fails while any operation lacks a `parity`
declaration. Snapshot, opt-in snapshot, viewer, static reference, and
discovery modes count as **partial**, not equivalent to a production
endpoint. A declaration is an inventory claim; it is not a test result.
Use the runtime evidence below before deciding to replace Python.

This checkpoint has 1,257 upstream operations: 32 restricted defaults,
2 snapshot-only opt-ins, and 1,223 unsupported. No production
operation has earned a full-parity declaration. Offline CLI and library
work can be useful without increasing HTTP coverage.

## Evidence required by workflow

| Workflow | Proof required before promotion |
| --- | --- |
| Schema and persisted state | Native Go reads/writes on disposable copies; downgrade or restore strategy; versioned migrations, restart and interrupted transaction tests. |
| App, artifact and deployment lifecycle | Native validation and preview; verified activation and rollback through isolated adapters; idempotence on retries and process restart; unmistakable failure state and no partial promotion. |
| Accounts and permissions | Cross-team and cross-project negatives; default-deny scopes; revocation and session expiry; no credentials, auth data, or private identifiers in logs. |
| Jobs and integrations | Durable job history, cancellation, and exhaustion tests; synthetic deterministic provider fixtures, safe default binds and an explicit switch for any real external service. |
| CLI, HTTP, UI and SDK | Exact shape and failure comparisons for supported modes, authenticated contract tests, browser end-to-end tests and upgrade compatibility. Record intentionally changed semantics instead of silently preserving a bad assumption. |
| Packaging and resource use | Rebuild from exact pinned source; install/upgrade checks and reproducible same-workload CPU, memory and tail latency. Changing features cannot be called a performance win. |

Keep state and secrets isolated during all proofs. Declared coverage and
green unit tests are necessary but cannot establish production cutover
readiness. A production rollout needs a separate plan for backup and
restore, controlled compatibility testing, health checks and operator
approval. No production actions are performed by the checker.
