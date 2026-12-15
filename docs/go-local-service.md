# Run one verified static release locally

`noust-go release serve-local` runs a **foreground Go service** for an
already-published [private static fixture](go-static-handoff.md). A local
supervisor owns the child process. This does not replace `noust web start`,
the Python service, a web server for real sites, or production deployment.

The release must already be the verified current selection. Supply the
actual release ID and the independently reviewed full-tree and root-index
SHA-256 pins. Never substitute a forecast or silently pick the newest
release. A pending switch is refused; use
[`release recover-local`](go-release-recovery.md) separately. Serving does
not activate, roll back, repair or write the workspace. The paired
workspace format is not supported here.

## Supervisor contract

Use an ordinary Linux user on a disposable root and a trusted local
filesystem. Start the pinned native executable directly, not via a
shell. Pass exactly the **write end of a new 0600 anonymous pipe** as file
descriptor 3, owned by the service's effective UID and GID. Stdout and
stderr must be open and neither can refer to the capability pipe, even
through a duplicated descriptor. Stdout must itself be a separate owned
0600 anonymous pipe (not also stderr) that the supervisor drains; the
service does not alter the inherited status flags on either pipe. Drain stderr separately or send
it to a working sink for ordinary error diagnostics. Missing, wrong-mode, non-pipe, and read-only
capability descriptors are refused. The supervisor must retain only
the intended read end and prevent other copies. The service cannot
prove who can read an inherited pipe or whether another reader exists.
Never use a regular file, terminal or logging pipe for the capability.

```text
noust-go release serve-local --root ROOT --current ID --sha256 TREE
  --index-sha256 INDEX --bind 127.0.0.1:0 --cap-fd 3
```

- Only the literal ephemeral IPv4 loopback bind is allowed. Read one
  64-character freshly generated hexadecimal capability and one newline
  from fd 3's peer, then expect EOF. Keep it in memory, never in command
  arguments, the environment, a file, or a log. Use the capability only
  after a valid ready receipt from this exact, still-running child.
- Stdout emits one JSON receipt with `status: "ready"`, `local_only: true`,
  `endpoint`, `current`, `sha256`, `index_sha256`, and `index_bytes`.
  It is emitted only after a private authenticated HTTP GET on **that same
  listener** has rehashed the approved bytes. The capability and readiness
  writes are bounded by the startup deadline and cancel on shutdown; if
  readiness is absent, discard any private capability already received.
  This receipt is a startup result, not an ongoing liveness guarantee.
- Send only direct HTTP/1.1 GET or HEAD for `/` or `/index.html` to that
  endpoint with `Authorization: Bearer <capability>`. Do not proxy,
  redirect, trace or use browser state. The handler returns inert
  attachments, never renders HTML or serves arbitrary paths. Each
  authorized request reverifies that exact selection; an observed change
  or unverifiable root revokes the running preview. No automatic adoption.
- Send SIGTERM or SIGINT to the exact child and reap it. It stops
  accepting new connections and allows up to five seconds for active
  requests to finish. A timed-out drain closes pending connections and
  exits nonzero. Restart only after exit, by launching the same command
  with a fresh capability pipe. It verifies the same release again
  and binds an ephemeral endpoint afresh with a new capability. No PID file, daemonized
  fork, service manager, persistent secret or automatic restart. The supervisor is responsible for
  termination and cleanup; this is not a parent-death monitor.

The Python console uses a generated systemd unit
(`noust web start --under-systemd`), active-and-port readiness and Uvicorn
shutdown. This service demonstrates the process boundary in Go using
actual verified HTTP bytes and signal handling, without the Python console
lifespan, system units, accounts, workers, public listeners, TLS or application
process management. It is not hardening against an untrusted same-UID owner.

## Reproduce the proof

With the pinned [Go build tools](GO.md#build-and-verify) and warmed module
cache, run from the repository root as an ordinary Linux user. The tests
create a private fixture, not a server installation.

```sh
umask 077
lab=$(mktemp -d)
bin="$lab/noust-go"
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
CGO_ENABLED=1 go build -mod=readonly -buildvcs=false -trimpath -o "$bin" ./cmd/noust-go
export NOUST_TEST_STATIC_CLI="$bin"
export NOUST_TEST_STATIC_CLI_SHA256="$(sha256sum "$bin" | cut -d' ' -f1)"
go test -mod=readonly -count=1 -v -run 'TestStaticServiceNativeProcess|TestReleaseServeArguments|TestServiceDrain' \
  ./cmd/noust-go ./internal/releasedaemon
```

Check for PASS, not SKIP. The fixture launches fresh processes with an
empty PATH, verifies authenticated GET and HEAD, sends a real SIGTERM,
observes the listener close, restarts against the same pinned selection
and confirms the former capability no longer works. Unknown pins,
a missing, nonprivate, or stdio-aliased capability pipe, a pending-switch
marker and modified bytes produce no readiness or credential. A full supervisor stdout also does not
prevent SIGTERM during startup or change shared output flags. The fixture
stays unchanged across service runs.
Separate controlled in-flight handlers prove bounded drain and timeout
behavior without a timing-dependent application workload. A verified,
installed copy of the same native executable also works as the test input.
