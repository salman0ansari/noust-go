# Disposable static restore rehearsal

`StageStatic(ctx, src, want, dst)` turns an independently pinned,
[portable static app archive](README.md) into a closed local docroot.
**It never activates, replaces or serves a site.** There is no production
restore, live backup, HTTP handler, shell, cloud client or key lookup.
The [local backup CLI](../../docs/go-backup-local.md) is a restricted caller
for independently pinned `.test` fixtures only.

## Destination and limits

* An ordinary, non-root user with matching real/effective user and group
  IDs supplies a **new** `site` path in an empty 0700 directory they own.
  The clean absolute path must be `/tmp/.../noust-restore-<nonce>/site`.
  Use a fresh `os.MkdirTemp` parent with prefix `noust-restore-`; the nonce
  is 6–64 ASCII characters (letters, digits, hyphens or underscores).
* Below `/tmp`, every ancestor must be owned by that user, not a symlink,
  not group/world writable and not a managed release root. Directory
  descriptors pin the walk. The parent is locked and rechecked by identity.
  An existing entry, including a symlink, empty destination or stale stage,
  is a conflict. Never use a live, shared or served directory.
* The caller must retain exclusive control over the isolated parent and its
  mount namespace. Advisory locks serialize cooperating writers; they are
  not protection against hostile processes running as the same user or root.
* Linux amd64/arm64 only. Private staging needs procfs, file/directory sync,
  advisory locking and kernel/filesystem support for
  `renameat2(RENAME_NOREPLACE)`. Unsupported platforms and unsupported
  atomic rename do not fall back to an overwrite-prone rename.
* The static subset is further limited to a nonempty `index.html`, 1,024
  descendants including directories, 16 MiB per file and 64 MiB total file
  content. A private compressed copy of at most 72 MiB plus one EOF probe
  byte is held in memory, not a buffer of expanded file contents.

## What success means

1. `want` must specify `EmptyTarget`, the target domain, backup ID and a
   trusted compressed length and SHA-256. The complete input passes
   `PreflightStatic`, including its manifest, tar and gzip end checks.
   The consumed bytes are copied into owned memory and rehashed before
   creating anything. The original stream is neither rewound nor reopened.
2. Only the verified app members are materialized in a private, new
   `.pending` tree. App/payload wrappers, manifest, owner IDs, modes and
   timestamps are not copied. The staging pass creates exclusive 0600
   regular files and 0700 directories. It syncs and closes files, then
   reopens them by checked identity and verifies each size and digest.
3. The sorted readback uses the same `noust-static-v1` digest framing and
   entry limits as `internal/release/artifact_linux.go`. The file handling
   follows that package's private descriptor contract in `fs_linux.go`.
   A successful receipt includes `release_sha256` for an **independent**
   release plan and `index_bytes`. This is not a publication command or a
   substitute for reviewing the source and pinning the expected digest.
4. A same-directory, no-replace rename commits the finished tree as
   `site`. The parent is then synced. The caller owns the completed
   disposable tree. No existing target is merged, deleted or rolled back.

Failures before commit return a zero receipt. Cleanup removes only entries
created by this attempt whose identities still match. If cleanup cannot be
confirmed, `ErrStageCleanup` requires inspection. A crash can also leave an
unpublished tree; a later request refuses to reuse it. After successful
rename, `ErrStageSync` returns **the receipt and an error** because the
finished directory is present but its crash durability is unknown. Do not
retry in place. An ordinary precommit failure may be retried only when the
caller has confirmed the isolated parent is still empty.

## Proof scope

`go test -race ./internal/backupgo` covers exact repacking, independent
release planning with no activation, competing writers, late destination
creation, changed input and exchanged parents, symlink and hard-link
refusal, readback tampering, cancellation, sync errors and rename failure.
Run as an ordinary user with a private temporary directory under `/tmp`.

An offline check also staged the synthetic Python and Go archives from
the [interoperability comparison](README.md#verification). All five files
matched through EOF (2,580 bytes). Both docroots matched their independent
release plans and repacked to the identical Go archive. No release was
activated, and no sealed, production or power-loss recovery was tested.
