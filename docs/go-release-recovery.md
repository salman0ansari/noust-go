# Recover a private static release after a process dies

This is for the native Go **disposable static release workspace** described
in [review, publish and rollback](go-static-handoff.md). It is not a web
server, a way to repair a Python installation, or a general deployment
engine. Use an ordinary Linux user and only prebuilt content you own. Keep
the root on a trusted local filesystem. No application build, script,
installation, service reload, credential or external network is involved.

If a publisher or rollback process dies while changing the selection, wait
until that process is gone. Do not manually change `current`, receipts or
the journal. Normal reads and other operations refuse a pending switch.
Recover the nominated, marked private root explicitly:

```sh
"$bin" release recover-local --root "$root"
```

`local_only: true` and `current` describe a verified private selection.
An empty `current` means no release is selected. The `recovery` result is:

| Result | Meaning |
| --- | --- |
| `none` | No pending switch. No new release was selected. |
| `restored` | The switch did not reach durable acceptance. Restore the verified previous selection, including no selection on a first publish. |
| `completed` | Acceptance was recorded. Verify the target, finish its successful-selection receipt if needed, and clear the pending switch. |

A receipt from an *earlier* successful release does not count as acceptance
of a new rollback. The recovery command fails closed if the journal,
selection or known artifacts do not agree. Do not retry a deployment
blindly. Use the exact release and artifact pins to check the result:

```sh
"$bin" release inspect-local --root "$root"
"$bin" release check-local --root "$root" --current "$id" --sha256 "$tree" \
  --index-sha256 "$index" --bind 127.0.0.1:0
```

The check makes one authenticated request over a private loopback pair and
exits. It checks the root index, not nested HTTP asset delivery. Artifact
contents in the verification below are also independently read from the
private selected tree. Neither path executes the content.

## Verify on synthetic artifacts

The developer fixture includes two small artifacts. Each has distinct HTML,
CSS and a 257-byte binary asset in a nested directory, with independent
SHA-256 hashes. The checked-in JSON also records the reference trace from
Noust 4.3.0, Python commit `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
Its real `ReleaseManager` (`src/noust/core/appdir/releases.py`), with
`RealFileSystem` (`src/noust/core/fs.py`), was run on a private /tmp fixture
with a fixed clock and a runner that refuses all operations. The reference
uses `new_release_dir`, `activate`, `current` and explicit older
`rollback`. It recorded a first publish, a failed atomic swap preserving
the old content, a successful update, a new manager reopening the same
bytes, and rollback. The three successful switches wrote relative
`current` links with one rename each. It did not run a host deployer,
web server, service, release hook or build. The separate Go journal and
gate checks are *not* Python parity claims.

From a checkout with the pinned Go toolchain and dependencies already
available, run as an ordinary Linux user. No Python is needed for these
checks. Offline use should set `GOPROXY=off GOSUMDB=off`.

```sh
work=$(mktemp -d /tmp/noust-recovery-check.XXXXXX)
bin="$work/noust-go"
CGO_ENABLED=1 go build -mod=readonly -buildvcs=false -trimpath -o "$bin" ./cmd/noust-go
export NOUST_TEST_STATIC_CLI="$bin"
export NOUST_TEST_STATIC_CLI_SHA256="$(sha256sum "$bin" | cut -d ' ' -f1)"
go test -mod=readonly -race -count=1 -v \
  -run '^TestStaticRecoveryKilledProcesses$|^TestNativeStaticRuntimeCLI$' \
  ./internal/release ./cmd/noust-go
```

Check for **PASS**, not SKIP. The production CLI starts in a fresh process
for each ordinary command, with an empty PATH and disposable HOME. The test
pins the native Go executable before starting it and checks for Python ELF
linkage. It can use an already verified installed binary instead of the
just-built executable; do not run the test during installation or an upgrade.
An optional `NOUST_TEST_STATIC_PREVIOUS_CLI` and
`NOUST_TEST_STATIC_PREVIOUS_CLI_SHA256` also run the flow starting from a
marked workspace made by the Go binary from before the journal. This is a
private format compatibility check, not a production migration.

The crash test kills a separate Go test process with **SIGKILL** while it
holds the real writer lock, for four checkpoints on first activation,
update, and rollback to a previously served release:

| Kill after | On restart |
| --- | --- |
| `prepared`, journal written before link change | Restore the old selection or leave no selection. |
| `switched`, target link durable before accepted | Restore the old selection, even when the target already had an older receipt. |
| `accepted`, gate accepted before receipt | Keep target, ensure its receipt exists. |
| `receipted`, receipt durable before journal cleanup | Keep target and remove the pending state. |

It checks the link at each phase, rejects ordinary reads of the pending
workspace, verifies exact selected bytes and successful receipt flags,
then tests idempotent recovery and a successful explicit rollback where
applicable. With the verified executable provided, recovery and the
one-request GET also run through that executable in fresh processes.
Without it, the core crash matrix still runs, but the standalone CLI
test skips. The phase pause exists only in the Go test process; it is
not a runtime flag or environment variable.

These checks are for **process death at named durable phases**, not sudden
power loss, corrupted files, untrusted local writers, or crashes during
unrelated staging steps. They do not introduce a remote listener, live
deploy, HTTP mutation, Python wrapper or production parity declaration.
The [cutover checker](go-cutover.md) remains authoritative for the gaps.
