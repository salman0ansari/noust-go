# Portable static app backups

This internal Go package writes and preflights one **unsigned, unsealed**
subset of Noust application backup format `2.0.0`. It is not a host backup,
a production restore command, or a backup service. The [local CLI](../../docs/go-backup-local.md)
restricts inspection and staging to synthetic `.test` domains.
The two stream operations below
never open a filesystem path. A separate [disposable staging API](STAGING.md)
can materialize a closed test docroot only. Neither flow runs external
programs, discovers databases, activates releases or contacts a server.

## Stream contract

* `WriteStatic(ctx, dst, identity, files)` takes explicit immutable regular
  file streams and sizes. It checks the inventory before output, infers
  parent directories, sorts in Noust's traversal order, then streams a
  single gzip member at level 6. Each file must end exactly at its declared
  length. On success it returns the stored byte count and lowercase SHA-256
  over the compressed bytes. The caller owns the streams, must select safe
  inputs and must discard partial output on error. **The archive itself
  contains the selected names and bytes in the clear.** Keep it private.
* `PreflightStatic(ctx, src, expectation)` requires an independently trusted
  checksum, size, expected domain, backup ID and explicit `EmptyTarget`.
  Unknown, occupied and schema-changing targets are refused before any
  input is read. This is a caller declaration, not a check of a real target.
  Success reports the format, file count, child directory count, app data
  bytes and integrity mode. It does not authorize extraction or rollback.
  Any failure returns a zero plan and a fixed error without raw paths,
  manifest values, file content or underlying storage messages.
* A matching hash detects changes against the pin, not who created the
  archive. This package neither generates nor verifies a catalogue sidecar,
  MAC, signing key or encrypted envelope. Do not accept an untrusted hash
  alongside its archive as proof of origin.

## Accepted subset

Reference: Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`,
`src/noust/managers/backup_manager.py` (`_generate_backup_id`,
`_detect_app_type`, `_create_locked`, `_write_archive`, `_add_tree`),
`core/utils.py` and `core/legacy_archive.py`.

* A lower-case dotted ASCII domain, its sanitized app name (at most 64
  bytes) and its `<domain-with-dashes>_YYYYMMDD_HHMMSS` ID. The manifest
  creation time is an independent local timestamp, optionally with six
  fractional digits: Python may advance an ID to avoid a collision.
* An in-place static app root with a regular `index.html` and no root
  indicators for Node, Next, Vite or Python. Only ordinary directories
  and non-executable regular files, no group/world-write or special mode
  bits. The writer emits 0700 directories and 0600 files, not original
  metadata. The reader also accepts explicit empty child directories.
* Sorted immediate directories, then sorted files, then recursion into
  those directories. Next comes `noust-backup/` and its `manifest.json`,
  byte-for-byte in the reference writer's field order and indentation.
  The three arrays `databases`, `globals` and `volumes` must be empty.
  No release-layout links, hidden files, legacy payloads or extra members.
* Names at most 99 bytes including the app root (before the directory
  slash), at most 16 relative components. Components start with an ASCII
  letter, digit or underscore and may also contain hyphens and dots, but
  cannot end in a dot or use a reserved device name. Duplicate, case-folded,
  missing-parent and file/directory collisions fail the whole plan.
* Up to 2,048 files, 4,096 app descendants, 32 MiB per file, 128 MiB of app
  data, 2 KiB manifest, 140 MiB expanded tar and 144 MiB compressed. These
  are Go profile limits, not Noust's general backup limits.
* Short USTAR headers or the Python writer's single fractional-mtime PAX
  extension. Headers, file padding, two zero terminator blocks, optional
  Python 10 KiB record padding, gzip CRC/length and final EOF are checked.
  No trailing bytes or concatenated streams. Unsupported, otherwise valid
  Noust archives can therefore be refused.

## Verification

Run `go test -race ./internal/backupgo` and `go vet ./internal/backupgo`.
The tests use synthetic streams, including a fixed reference manifest,
Python-style PAX framing, reversed inputs and a binary/empty-file fixture.
They do not depend on Python, an extracted tree or a running Noust.

A separate offline interoperability check used the same five synthetic
files as `TestPortableOrderAndRoundTrip` and Python 3.12.16 at the reference
commit. Both outputs contained 11 ordered members: the root, three child
directories, five files (2,580 bytes), the payload directory and manifest.

| Writer | Independent read |
| --- | --- |
| Python `BackupManager._write_archive` | Go preflight matched the counts and the Python-calculated SHA-256/size. |
| Go `WriteStatic` | Python `_read_manifest_in_place` matched the manifest. `_verify_impl(deep=False)` reported `checksum_ok`, `files_ok`, 11 members and the expected unsigned-MAC warning. |

For the latter check, Python supplied a separate synthetic unsigned
`BackupMetadata` sidecar for its catalogue lookup. Python also read the five
members through EOF and compared their bytes and order for both archives.
This was **not** a deep extraction, production restore, or sealed-backup test.
