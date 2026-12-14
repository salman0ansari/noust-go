# Offline Go preview: install, verify, switch, roll back

`noust-install` prepares a **private binary prefix** for one ordinary Linux
user. It never runs the payload, starts a service, changes PATH, edits a
database or contacts a package manager. Use an isolated scratch directory.
Do not point it at an existing installation or use it to replace `noust`.

The original server is a separate product path. Its [entry point](../pyproject.toml)
is `noust.cli.app:entrypoint` (Python 3.10+). The [Linux installer](../packaging/install.sh)
uses OS packages or a virtual environment with pip. [Self-update](../src/noust/managers/self_update.py)
can use pip or pipx and coordinates the running service; the
[container](../packaging/container/Dockerfile) installs a Python wheel and
uses Python for its health check. None of those paths are changed here.
The [console service](../src/noust/managers/console_service.py) generates
an absolute `noust web start --under-systemd` command for that Python
entry point; this preview does not implement a drop-in service launcher.

## Try two local builds

For development, use the [pinned Go toolchain and dependencies](GO.md#build-and-verify).
The installer itself uses only the Go standard library. The **payload**
still needs CGO for SQLite and a compatible Linux C runtime. These commands
use shell tools as a test driver, not as installer dependencies. With the
pinned modules cached, all builds below stay offline.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d)
  prefix="$lab/preview"
  tool="$lab/noust-install"
  export GOTOOLCHAIN=local GOPROXY=off
  CGO_ENABLED=0 go build -mod=readonly -buildvcs=false -trimpath -o "$tool" ./cmd/noust-install
  CGO_ENABLED=1 go build -mod=readonly -buildvcs=false -trimpath -o "$lab/a" ./cmd/noust-go
  CGO_ENABLED=1 go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w' -o "$lab/b" ./cmd/noust-go
  a=$(sha256sum "$lab/a" | cut -d' ' -f1)
  b=$(sha256sum "$lab/b" | cut -d' ' -f1)
  test "$a" != "$b"
  run() { env -i PATH= HOME="$lab" "$@"; }

  run "$tool" install --prefix "$prefix" --binary "$lab/a" --sha256 "$a"
  run "$tool" verify --prefix "$prefix" --sha256 "$a"
  cmp "$lab/a" "$prefix/bin/noust-go"
  run "$prefix/bin/noust-go" --version

  run "$tool" upgrade --prefix "$prefix" --expect "$a" --binary "$lab/b" --sha256 "$b"
  run "$tool" verify --prefix "$prefix" --sha256 "$b"
  cmp "$lab/b" "$prefix/bin/noust-go"
  run "$prefix/bin/noust-go" snapshot demo --root "$lab/synthetic"

  run "$tool" rollback --prefix "$prefix" --expect "$b" --sha256 "$a"
  run "$tool" verify --prefix "$prefix" --sha256 "$a"
  cmp "$lab/a" "$prefix/bin/noust-go"
  run "$prefix/bin/noust-go" --version
  printf 'Disposable test directory: %s\n' "$lab"
)
```

These are **two builds of the same source**, not a release-to-release
compatibility test. For externally supplied artifacts, verify the installer
and supply trusted, independently authenticated SHA-256 values. Hashing
an untrusted download and passing its own hash proves nothing about origin.
An empty PATH checks ordinary lookup independence, not isolation from
absolute executables. The installer has no process-launch path.

## What is checked

- Use canonical absolute paths without symlinks. The prefix must be absent
  under a private 0700 directory owned by the caller. No root or set-ID
  use. Use a trusted local filesystem with procfs, flock, directory sync
  and Linux `renameat2(RENAME_NOREPLACE)` (amd64 or arm64). Other processes
  running as the same user must not modify the tree.
- The source must be a single-link regular binary owned by this user,
  readable and executable by the owner and not writable by others. The
  staged copy is checked against the exact lowercase SHA-256 and Go build
  metadata (command path, native Linux architecture, CGO). Metadata is
  not a signature, health check or proof of feature compatibility.
- The prefix contains only a 0400 identity marker, a relative `bin`
  symlink, and up to 16 digest directories (0700). Each contains a 0500
  executable (up to 128 MiB) and a 0400 receipt bound to the digest and
  the prefix's path, UID, device and inode. Moving the prefix invalidates
  it. Verification rechecks **all** versions and rejects unknown contents.
  There is no automatic pruning or removal.
- A private-parent lock serializes cooperating writers. New directories
  publish without replacement. An upgrade or rollback replaces only the
  verified current `bin` symlink by atomic rename. `--expect` must match
  the current pin. One read-only exception: repeating a completed rollback
  succeeds when the requested target is already active and the expected
  previous version is still known. No history is inferred from that result.

## Interruption and limits

An interruption can leave a private `.noust-stage-*` sibling or a complete
but inactive version. Never execute anything in a staging directory. Verify
the target digest before retrying: an operation can fail after publication
(e.g., directory sync or output failure). If the old digest verifies,
retry with that exact expected digest. A rollback target is a known,
verified version, **not necessarily one previously active or healthy**.
If neither digest verifies, stop and inspect; do not overwrite the tree.
Use a fresh prefix for another rehearsal.

Binary rollback affects future launches only. It does not restart running
processes, undo app releases or downgrade a database. Resolve any pending
app release switch with a compatible runtime first; an older CLI may lack
`release recover-local`. This is not a system installation, service or
package-manager upgrade, signed distribution, server migration, or
production [cutover](go-cutover.md).
