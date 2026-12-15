# Exporting a reviewed static demo

`ExportStatic(ctx, dst, app, files, protectedRoots)` writes **one new, private,
unsigned and unencrypted** Noust 2.0.0 static archive. It does not open the
source tree, select a release, authorize an owner, change a workspace, or
perform a restore. The caller must provide a verified, detached `.test`
selection, immutable regular-file streams and both real protected roots
(snapshot and release). Keep the archive private: it contains the selected
names, bytes and app metadata in the clear. No redaction of content is possible.

## Inputs and containment

* Use the [portable writer's profile](README.md) and the narrower
  [restore limits](STAGING.md): nonempty root `index.html`, at most 1,024
  descendants including inferred directories, 16 MiB per file, 64 MiB of
  app data and 72 MiB stored. Non-index files may be empty. The file-only
  input cannot represent empty directories: the upstream selector must
  refuse them, not discard them. No paths to source files are accepted.
* Supply a clean, absolute **new** `/tmp/.../noust-export-<nonce>/site.tar.gz`.
  The nonce is 6–64 ASCII letters, digits, hyphens or underscores. The parent
  must already be empty, caller-owned and 0700; use a fresh `os.MkdirTemp`
  directory. Never choose a served or shared location. Below `/tmp`, ancestors
  must be caller-owned and not group/world writable. Both protected roots
  must be private existing 0700 directories. Root and set-ID callers are refused.
* The walk pins directories without following links. Check all three locations
  for path and device/inode ancestry overlap, reject managed marker ancestors
  and compare the identity chains again before and after publication.
  The output parent is locked nonblockingly. This assumes ordinary private
  directories, a trusted mount namespace without bind aliases, and exclusive
  control by the caller. Advisory locks cannot exclude a hostile same-UID
  process, root or mount changes.
* Linux amd64/arm64 only, with procfs, flock, file and directory sync and
  `renameat2(RENAME_NOREPLACE)`. No overwrite fallback. Unsupported platform
  or no-replace operation returns `ErrExportUnsupported`.

## Commit and recovery

1. Check the bounded metadata and destination before reading any streams.
   Write through `WriteStatic` to an exclusive, single-link 0600 `.pending`
   file under the pinned parent. Sync it, reopen by identity, close the writer,
   and run `PreflightStatic` over the stored bytes with the writer's length and
   digest. Any malformed stream, name collision, limit or integrity failure
   aborts. The adapter does not buffer a second archive.
2. Recheck the private layout, pending file and cancellation before the
   same-directory atomic no-replace rename. A rival that wins the filename
   is never displaced. A precommit failure yields a zero receipt. Cleanup
   unlinks only the identified pending file, never a replacement or a second
   name. `ErrExportCleanup` or a crash requires inspection; stale files are
   not reused. There is no implicit retry.
3. After rename, finish directory sync, a bounded rehash of the held inode
   and final layout and file checks, even on late cancellation. Never remove
   the published name. If any check fails, `ErrExportSync` returns the earlier
   aggregate plan only, **no compressed pins**. The file may be present:
   inspect it separately instead of retrying. A subsequent client-output
   failure likewise cannot undo publication.
4. Only success returns `Artifact` (compressed length and SHA-256) plus
   `Plan` (counts, manifest version and integrity label). These are not
   signatures. Sync establishes the filesystem's normal guarantees, not
   permanent retention: a temporary filesystem can disappear on reboot.

Run `go test -race ./internal/backupgo` and `go vet ./internal/backupgo` as
an ordinary user with a private temporary directory under `/tmp`. Synthetic
tests compare deterministic exports against the unchanged portable writer,
inspect and stage the results, verify exact restored bytes and compare the
independent release-plan digest. They also simulate rivals, directory swaps,
interrupted readers, sync errors, corruption and uncertain cleanup. They
do not simulate physical power loss or use production inputs.
