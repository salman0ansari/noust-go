# Handoff an already-published private release in one Go process

Use an ordinary Linux user, a disposable **ordinary** release root and a
trusted local supervisor. This mode does not deploy, publish, roll back,
repair a switch, execute HTML or adopt a paired root. The original
[`serve-local`](go-local-service.md) still verifies each request against
the current filesystem selection and fails closed on drift. This separate
mode intentionally serves exactly the last captured, accepted version.

## Supervisor protocol

Launch the exact executable directly with the same boot flags as
`serve-local`:

```text
noust-go release serve-reload-local --root ROOT --current ID --sha256 TREE
  --index-sha256 INDEX --bind 127.0.0.1:0 --cap-fd 3
```

Use separate, same-owner UID/GID, 0600 anonymous pipes: the stdout
readiness/ack writer, the capability writer on fd 3, and the control
reader on fd 4. Keep stderr separate and drain it. The supervisor must
keep only its intended pipe ends private, including the control writer.
The service validates ownership, access direction and distinct
device/inode identities, and uses independently opened nonblocking
descriptors. It cannot prove who inherited another end.

Read the private one-shot capability, and the ordinary authenticated
startup receipt with explicit `generation:0`. The sole HTTP listener is
still 127.0.0.1 with an ephemeral port. Only authenticated GET or HEAD to
`/` or `/index.html` is allowed; there is no HTTP control endpoint. The new
mode returns `X-Noust-Generation` only with a successful representation.
Do not log, forward or persist the capability.

Before requesting a handoff, separately publish or select the candidate
using the existing operator release workflow. Pass the exact current
accepted generation and ID, newly selected ID and independently reviewed
full-tree and index SHA-256 values. Send exactly one canonical JSON object
and LF, total at most 512 bytes, then wait for its receipt before another
frame. Use exactly the shown field order with no added space, fields or
duplicates; replace the example placeholders with the actual pins.

```text
{"expect_generation":0,"expect_current":"OLD_ID","current":"CANDIDATE_ID","sha256":"TREE_SHA256","index_sha256":"INDEX_SHA256"}
```

- `accepted` means a verified receipted candidate from the same root
  was captured under its ordinary release lock. The receipt contains
  `generation`, `current`, `sha256`, `index_sha256` and `index_bytes`,
  alongside the status. It refers to exactly the bytes now available over
  the original connection address and capability.
- `rejected` means no swap. The same fields describe what remains served,
  not the submitted candidate. Stale generations (even after A→B→A),
  unchanged selections, mismatched pins, a replaced root, writer lock,
  pending journal or unverifiable data all refuse.
- Missing acknowledgement is **uncertain**. Do not replay automatically or
  roll back the filesystem on a guess. Query the existing authenticated
  representation and generation. A failed write stops local control while
  leaving the last accepted bytes available until the child is stopped.
  Malformed, oversized, partial and EOF input likewise retire control.
  A new launch is required to establish another control channel.
- SIGTERM/SIGINT cancel even idle or partial supervisor input and stop new
  HTTP admissions. Accepted requests may finish within the existing
  five-second drain. Each request retains exactly one immutable capture;
  it cannot contain a mixture of the old and new revisions.

This mode captures only the approved root index, at most 1 MiB, never the
whole tree in memory. It still verifies the complete bounded tree before
capture. One verification, eight connection slots and one current capture
bound simultaneously retained application data; there is no served revision
history. The supervisor controls progress, so verified old bytes may
intentionally remain available while the on-disk selection is different.
No system service, host configuration, public listener or production
availability promise is involved.
