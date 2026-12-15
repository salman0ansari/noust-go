# Inspect a static test backup, then stage a private copy

These commands accept one **unsigned, unencrypted** Noust 2.0.0 static
test archive on stdin. Inspection is read-only. Staging creates a new
directory of ordinary files; it never activates, serves, executes or
replaces anything. Neither command opens a Noust database, reads a live
configuration or registers a web endpoint.

Use only trusted, non-sensitive test fixtures for a reserved `.test`
domain. An archive and hash from the same unknown source do not establish
authenticity. Never pipe remote content into these commands.

To produce the archive from a pinned registered app and a reviewed
selection, use the separate [site backup workflow](go-site-backup.md).
Neither command below writes an archive.

## Reproduce the five-byte example

[Build `$bin`](GO.md#build-and-verify) and run from the repository root as
an ordinary Linux user. This [small Go program](../internal/backupgo/testdata/demo.go)
creates a fixed archive containing only the literal `first` as `index.html`.
It accepts no file paths or app content. Its only output besides the
archive is the expected size and checksum on stderr.

```sh
umask 077
work=$(mktemp -d /tmp/noust-backup-XXXXXXXX)
archive="$work/demo.tar.gz"
go run -mod=readonly ./internal/backupgo/testdata/demo.go --stdout > "$archive"
wc -c < "$archive"
sha256sum "$archive"
```

The Go 1.23.12 build produced **339 bytes** and the digest below on
repeated runs. Stop on any error or unexpected difference. Other Go
versions may compress differently. For any other fixture, obtain the
expected compressed size and digest independently from its trusted
producer. Do not simply calculate a replacement pin from an unknown file.

```sh
digest=3d577dde132aeefb9d4048ba9b2616d103830509c96d9b92a0a3fc997685a1b6
"$bin" backup inspect-local - \
  --domain demo.example.test --id demo-example-test_20261213_140001 \
  --size 339 --sha256 "$digest" < "$archive"
```

The JSON report should say `files: 1`, `directories: 0`, `data_bytes: 5`,
`integrity: unsigned-unsealed-sha256` and `activated: false`.
Inspection never decides whether, where or how to restore the contents.

To materialize that exact example, explicitly supply a **new** `site`
path under a fresh, empty 0700 parent. The archive does not choose this
location. `--empty` expresses intent; the tool verifies emptiness and
ownership instead of trusting the flag.

```sh
private=$(mktemp -d "$work/noust-restore-XXXXXXXX")
"$bin" backup stage-local - \
  --domain demo.example.test --id demo-example-test_20261213_140001 \
  --size 339 --sha256 "$digest" --empty --output "$private/site" < "$archive"
printf '%s' first | cmp - "$private/site/index.html"
```

The staged report also includes `index_bytes: 5` and the [release-tree
digest](../internal/release/README.md#what-is-checked)
`30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18`.
This is **not** the compressed archive checksum. The output is not a
release receipt. No selected release changes. Never expose this directory
to a web server; the general static profile does not sanitize HTML or
scripts. Account for the archive and staged files in your own cleanup.

## Input and failure contract

* The dash is required immediately after the command name. Use separate
  flag values as shown, a lowercase digest and a positive decimal byte
  count. Stdin must reach EOF after exactly that many compressed bytes.
  Both commands reject trailing data and read at most one byte beyond the
  declared count. Close the producer; interruption cancels a blocked read.
* [Inspection limits](../internal/backupgo/README.md#accepted-subset):
  up to 144 MiB compressed, 128 MiB app data, 32 MiB/file. No database,
  volume, link, encrypted envelope or general-purpose tar extraction.
* [Staging requirements](../internal/backupgo/STAGING.md): Linux amd64/arm64
  with atomic no-replace rename and a trusted local filesystem; 72 MiB
  compressed, 64 MiB app data, 16 MiB/file and 1,024 entries. Staging
  buffers the bounded compressed input, validates it before creating
  content and verifies the staged tree before the final rename. Keep
  exclusive control of the whole destination. Existing output is refused.
* Exit 0 prints only a JSON summary. Exit 2 means invalid arguments. Exit
  1 means refusal or runtime failure. If directory sync or writing the
  report failed **after** a successful rename, the stage may already exist.
  Check the private destination and stderr; do not retry in place. A
  successful inspection is not an authentication or a production restore.

For the synthetic, separately approved queue and rollback path, run the
[static recovery test](go-static-recovery.md). It is not a CLI deployment.
