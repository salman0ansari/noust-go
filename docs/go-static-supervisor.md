# Supervise one pinned foreground static release

`noust-go release supervise-local --root ROOT --current ID --sha256 TREE
--index-sha256 INDEX` manages one owned held-release child for a disposable
ordinary Linux release workspace. It is not systemd, a deploy operation, an
account control, or a replacement for a host service. It starts stopped and
does not edit the selected release. Use the actual ID and independent tree
and index SHA-256 from the [reviewed fixture](go-static-handoff.md).

Run as an ordinary unprivileged account with Linux procfs, pidfd and
loopback support. A trusted local harness must give the supervisor separate
**owned 0600 anonymous pipes** for stdin (commands) and stdout (receipts);
stderr cannot alias either. Terminal, redirected files, named FIFOs and
aliased pipes are refused. There is no Unix/TCP command socket or process
adoption. No arbitrary program, port, flags, PID, shell, environment file
or service manager can be supplied. EOF or termination ends management;
it observes, stops and waits for its own child.

## Protocol

Send exactly one canonical compact JSON line per request, with fields in
this order. Sequences begin at 1 and must be contiguous. For example:

```json
{"seq":1,"op":"status"}
{"seq":2,"op":"start"}
{"seq":3,"op":"restart"}
{"seq":4,"op":"stop"}
{"seq":5,"op":"quit"}
```

The only operations are `start`, `status`, `stop`, `restart`, and `quit`.
Frames are at most 128 bytes including LF. No idle timeout is required to
keep a valid private session open; an incomplete frame times out. Bad
framing or a broken receipt pipe ends management and cleans up the child.
A duplicate, stale or gapped sequence is refused without acting or
advancing the next expected value. An in-order recognized operation
consumes its sequence even when its action is refused or fails.

Each well-formed command has one small acknowledgement with `seq`, `op`,
`result`, `state`, `local_only` and `instance`. A refusal/failure includes
a fixed `reason` code. States are `stopped` or `running`; only a running
receipt has the diagnostic child PID, ephemeral loopback endpoint and
release/index pins and size. The instance is initially 0 and increments
on verified fresh readiness, not on a repeated command. A status response
is observed child state plus its verified initial READY, not ongoing
application health. Results include `status`, `started`, `stopped`,
`already-stopped`, `restarted`, `quit`, `refused` and `failed`. Restart
when stopped can result in `started`. Use the next sequence to query
status on the same live transport if a prior receipt is uncertain; do
not automatically replay or adopt children on a new run.

## Restart boundary

The supervisor holds the original workspace identity in memory. It verifies
the exact current pin before touching the old child. If the selected release
or workspace changed, an active restart is refused and the held child is
left alone. After a successful preflight, it signals only its own child and
waits to reap it **before** launching the replacement. It never starts a
replacement after a forced or unconfirmed stop. A failure after the old
child stops leaves the supervisor stopped; there is no automatic retry or
rollback. No release lease is held during any signal, process I/O or wait.

The child is a fixed same-binary `serve-reload-local` invocation, without
external environment or handoff commands. Its existing startup probe
verifies the authenticated served bytes. The supervisor checks the child's
private readiness and the boot root again; it does not dial a reported port.
The child capability is discarded, never returned or written to a log.
The ephemeral endpoint is diagnostic, not a usable access grant. This is
not a production supervisor or an availability guarantee. If a child
cannot be reaped, the command does not claim it stopped, and does not
start a second child.

## Optional recovery from a child failure

Append the literal `--recover-on-failure` after the four pin options to opt
in. The controller still starts stopped. Every acknowledgement in this
mode includes `"recovery":{"state":"idle","used":0,"max":2}` when first
started; the extra object is absent in default mode. Read each receipt
before sending the next command. No event or capability is emitted
spontaneously, including when an automatic attempt runs.

Only a previously verified READY child that the controller actually reaps
after a nonzero exit or fatal signal is eligible. Zero exit, uncertain wait,
failed startup, prior explicit stop, closed command input and controller
termination never trigger an automatic launch. An in-order stop, quit or
explicit start/restart takes precedence over a pending timer when dequeued;
stale commands and status cannot spend or cancel it.

The first automatic attempt waits 1 second after confirmed exit; the second
waits 2 seconds. Both require the original root and exact release pins
before launching the same binary, and again after that child proves READY.
Only attempts actually entered spend the lifetime budget of two. An
automatic attempt that fails to start or verify, a mismatched root/pin, or
exhaustion stops further automatic recovery for the session. Successful
manual starts can arm the remaining budget while the policy is not
terminal; they never replenish it.

The policy states are `idle`, `armed`, `scheduled`, `blocked`, `failed`,
and `exhausted`. A successful second attempt can be `running` and
`exhausted` at the same time. A provisional process that has not proved
READY never appears in a receipt. There is no retry after an uncertain
reap, process adoption, restart policy on a public port, host service,
or disk-persisted process manager.
