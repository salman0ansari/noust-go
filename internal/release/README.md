# Local static releases

Rehearse a release switch on Linux as an ordinary user. This is **not**
`noust create`, `update` or a way to manage a live Python installation.
Only use a new, disposable root and prebuilt test content you own. Nothing
is built, interpreted, served or sent over the network.

For a bound review, publication under one lock, full current verification
and explicit older-target rollback, use the separate
[reviewed handoff](../../docs/go-static-handoff.md). The lower-level commands
below still work. Do not mix two workflows while a review is outstanding.

## Try two releases

With the native `noust-go` binary in your path, prepare an isolated example:

```sh
work=$(mktemp -d)
root="$work/app"
src="$work/dist"
mkdir -m 700 "$src"
printf '%s' first > "$src/index.html"
noust-go release init --root "$root"
noust-go release plan --root "$root" --source "$src"
```

The first plan's `sha256` for exactly those five bytes and that filename is
`30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18`.
Inspect the source before trusting a digest. A plan hashes the tree without
publishing anything. Its `id` is a forecast; use the **actual stage id** below.

```sh
noust-go release stage --root "$root" --source "$src" \
  --sha256 30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18
# Replace FIRST_ID with the id printed by stage.
noust-go release verify --root "$root" --id FIRST_ID
noust-go release activate --root "$root" --id FIRST_ID

printf '%s' second > "$src/index.html"
noust-go release plan --root "$root" --source "$src"
# Review the second digest, then replace SECOND_SHA256 and SECOND_ID.
noust-go release stage --root "$root" --source "$src" --sha256 SECOND_SHA256
noust-go release activate --root "$root" --id SECOND_ID
noust-go release status --root "$root"
noust-go release rollback --root "$root"
noust-go release rollback --root "$root" --id SECOND_ID
```

Commands emit JSON on success. Exit code 1 means a runtime refusal or
failure; 2 means invalid arguments or an unsupported operation. Optional
`--commit` (7 to 64 lowercase hex digits) labels the id with its first
seven digits. It does not fetch or authenticate a Git revision.

## What is checked

* Paths must be absolute, clean and disjoint. The root cannot exist on init
  or nest under another fixture. Use a trusted local filesystem supporting
  Linux procfs descriptor paths, advisory locks, rename and directory sync.
  The owner must control the fixture; do not mount anything beneath it,
  allow untrusted same-user writers, or use a shared/network filesystem.
* Source directories and files must be owned by the caller, with no group
  or world write access. No hidden entries, links, executable files, special
  files, privilege bits, control characters or backslashes in entry names.
  Keep a nonempty, regular `index.html` at the top level. Limits: 1,024
  entries, 16 nested directories, 16 MiB/file, 64 MiB/tree, 128 releases.
  There is no pruning. Start a new fixture when full.
* The tree digest is SHA-256 over `noust-static-v1` and a NUL byte, followed
  by depth-first entries sorted by UTF-8 name bytes within each directory.
  Directories contribute `D`, relative path, NUL. Files contribute `F`,
  relative path, NUL, decimal byte count, NUL, then the exact file bytes.
  Paths use `/`. Timestamps and modes are not part of this digest.
* Stage copies into a private temporary directory, checks the pin, writes
  a root-bound checkpoint, rehashes the copy and renames it into
  `releases/ID`. Files are 0600, directories 0700. HMACs bind checkpoints
  and successful activation receipts to a root, purpose, id and digest.
  Their key lives in the private root. This detects accidental corruption
  and swapped records, not a hostile owner or an untrusted publisher.
* Status checks metadata, not all file contents. `verify` rehashes the
  selected artifact. A switch checks the target and the current fallback,
  then renames a relative `current -> releases/ID` link atomically. It checks
  the selection, content and static index again before recording success.
  A failed post-switch gate or cancellation attempts to restore the prior
  selection (no link on the first activation). A restore error leaves the
  journal for explicit recovery. A non-cooperating reader could observe
  the candidate briefly; the CLI serializes operations with a nonblocking lock.
* `served` means a successful local selection, **not** live traffic.
  Automatic rollback selects the newest older previously active id, skipping
  never-activated stages. Explicit rollback requires a previously active id;
  use activate for a new stage. All releases are retained. A corrupt fallback
  blocks switching. The protected journal records whether the switch
  was prepared or had a positive gate. A prior receipt for the target is
  not a decision for this switch.

## Recover an interrupted switch

```sh
noust-go release recover-local --root "$root"
```

Normal release operations refuse a pending switch under the same lock.
An intact prepared journal restores the verified prior selection (or no
selection on first activation). An intact accepted journal completes the
verified selected target's receipt; it never rolls back an accepted switch.
The result contains `local_only: true`, a `recovery` value of `restored`,
`completed` or `none`, and `current` (empty when unselected). Running
again on the resulting clean fixture reports `none`.

Recovery honors durable journal, relative link and receipt evidence. It
refuses unexplained paths, an inconsistent receipt, a torn first draft
without authenticated intent, or corrupt release bytes. If it refuses, do
not edit internal files or remove a live selection. Check that the owner,
filesystem and content are intact, or use a separate disposable fixture.
A crash during the earlier stage copy or init is outside switch recovery.
Unexpected I/O or capacity errors can still require operator inspection.
These checks do not prove recovery after disk loss or power loss, detect
restoring an entire root snapshot, or defend against the owning user.
See [process-death recovery and its tests](../../docs/go-release-recovery.md).

The relative link, UTC ids and static gate follow the ideas in
[`ReleaseManager`](../../src/noust/core/appdir/releases.py) and
[`activate_release`](../../src/noust/deployers/lifecycle.py). This subset
does not read a production database, migrate data, run hooks, restart a
service, configure a web server or test HTTP health. It intentionally uses
a private format, stricter static checks and a separate CLI.
