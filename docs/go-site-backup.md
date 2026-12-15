# Back up a reviewed static fixture

`site backup-local` creates one **unsigned, unencrypted** Noust 2.0.0
archive from a [reviewed owner and selection](go-bound-site.md). There is
no raw source path: the content comes only from the selected, verified
private release. Only use synthetic, trusted, non-sensitive test files.
HTML, JavaScript and other file contents are **not** sanitized.

The archive carries the static files, reconstructed nonempty directories
and a format manifest. It contains no workspace markers, ownership
database, release history, session data or backup catalogue. It is not a
production backup, installation, signature or authorization to deploy.

## Verify the round trip

Use an ordinary Linux amd64 or arm64 account with `/proc`, a trusted
local filesystem supporting atomic no-replace rename, and a private
empty output parent. [Build the CLI](GO.md#build-and-verify) and keep
`$bin` set. This example uses `jq` to read the CLI's JSON, and
`sha256sum`, `wc` and `cmp` for independent checks.

The example creates a new synthetic registration, selects one disposable
artifact and checks its known tree and index digests. It exports **14
bytes in four files**, including three binary bytes and one empty file.
It then inspects the archive and reconstructs a separate, inactive tree.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d /tmp/noust-example-XXXXXXXX)
  demo="$lab/inventory"
  root="$lab/releases"
  src="$lab/source"
  mkdir -p "$src/assets/img"
  printf '\000\377\001' > "$src/assets/img/tile.bin"
  printf '%s' 'body{}' > "$src/assets/theme.css"
  : > "$src/empty.txt"
  printf '%s' first > "$src/index.html"

  # A new demo includes east/shop/production as a synthetic label.
  "$bin" snapshot demo --root "$demo" --profile static > "$lab/demo.json"
  seed=$(jq -er 'select(.demo and .profile == "static") | .sha256' "$lab/demo.json")
  "$bin" snapshot edit --root "$demo" --expect "$seed" -- \
    app create shop.example.test --type static \
    --team east --project shop --environment production > "$lab/app.json"
  generation=$(jq -er 'select(.result.deployed == false) | .sha256' "$lab/app.json")

  # The first digest pins the tree; the second pins the file alone.
  tree=4ada384a11dbae28f8e649f14973aba87a08b8eb3f8e4b0cd4eec0ba517e89bb
  index=a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e
  "$bin" release init --root "$root" > "$lab/init.json"
  "$bin" release review-local --root "$root" --source "$src" > "$lab/artifact.json"
  jq -e --arg t "$tree" --arg i "$index" \
    '.local_only and .expected_current == "" and .sha256 == $t and .index_sha256 == $i' \
    "$lab/artifact.json" > /dev/null
  "$bin" release publish-local --root "$root" --source "$src" \
    --sha256 "$tree" --review - < "$lab/artifact.json" > "$lab/publish.json"
  id=$(jq -er 'select(.changed and .index_bytes == 5) | .current' "$lab/publish.json")

  # Repeat the same ten explicit options. No path comes from stdin.
  set -- --static-root "$demo" --expect "$generation" --root "$root" \
    --app shop.example.test --team east --project shop --environment production \
    --current "$id" --sha256 "$tree" --index-sha256 "$index"
  "$bin" site review-local "$@" > "$lab/site.json"
  "$bin" site verify-local "$@" --review - < "$lab/site.json"

  # Only this command produces the archive. Keep the receipt separate.
  dest=$(mktemp -d "$lab/noust-export-XXXXXXXX")
  archive="$dest/site.tar.gz"
  "$bin" site backup-local "$@" --review - --output "$archive" \
    < "$lab/site.json" > "$lab/receipt.json"
  jq -e --arg t "$tree" --arg i "$index" \
    '.local_only and (.activated == false) and .release_sha256 == $t and
     .index_sha256 == $i and .files == 4 and .directories == 2 and
     .data_bytes == 14 and .integrity == "unsigned-unsealed-sha256"' \
    "$lab/receipt.json" > /dev/null
  backup=$(jq -er .id "$lab/receipt.json")
  size=$(jq -er .size_bytes "$lab/receipt.json")
  digest=$(jq -er .checksum "$lab/receipt.json")
  test "$(wc -c < "$archive")" -eq "$size"
  test "$(sha256sum "$archive" | cut -d' ' -f1)" = "$digest"

  # No selection changes. Stage only to another new private directory.
  stage=$(mktemp -d "$lab/noust-restore-XXXXXXXX")
  set -- - --domain shop.example.test --id "$backup" --size "$size" --sha256 "$digest"
  "$bin" backup inspect-local "$@" < "$archive"
  "$bin" backup stage-local "$@" --empty --output "$stage/site" \
    < "$archive" > "$lab/staged.json"
  jq -e --arg t "$tree" \
    '(.activated == false) and .release_sha256 == $t and .index_bytes == 5' \
    "$lab/staged.json" > /dev/null
  for f in index.html assets/img/tile.bin assets/theme.css empty.txt; do
    cmp "$src/$f" "$stage/site/$f"
  done
  printf 'Four files restored and verified. Private test folder: %s\n' "$lab"
)
```

The shell prints the private temporary directory so you can account for
the files afterward. Keep it private. No network, service or production
state is needed. Staging does not replace or activate anything.

## Review and output contract

1. Repeat all ten site selectors and pins from `site review-local`.
   Read that exact compact JSON from stdin with `--review -` (2 KiB
   maximum, optional final LF). A verification report is not a review.
   A changed generation, extra release stage, switch or normal rollback
   requires a fresh review. No auto-discovery or implicit retry.
2. The reader holds the static lease, then the release lease. It captures
   the same regular-file bytes it hashes, checks the whole tree and index
   against the pins and rechecks selection and ownership. Only after
   **both checks return successfully** can publication begin. A later
   change does not rewrite the detached snapshot. This is a point-in-time
   read, not an atomic operation across three roots.
3. The only output pathname is an explicit
   `/tmp/.../noust-export-<nonce>/site.tar.gz`. Use 6–64 ASCII letters,
   digits, underscores or hyphens for the nonce. Create the **empty 0700**
   parent yourself outside both workspaces. Keep all ancestors below
   `/tmp` under your control and not writable by other users. Do not use
   symlinks or shared/served directories. Keep receipts somewhere else.
   The archive is 0600 and cannot replace a prior name. A trusted owner,
   exclusive control of paths and reliable local locking are required.
4. Both the [static format](../internal/backupgo/README.md) and the
   [private staging subset](../internal/backupgo/STAGING.md) must fit.
   Limits: 1,024 descendants including directories, 16 MiB per file,
   64 MiB file data in total, 72 MiB compressed. The reader holds the
   bounded file data in memory. Empty regular files are preserved.
   Empty directories, unsupported names, ambiguous case variants, app
   build markers and links are refused rather than silently omitted.
5. Exit 0 returns a JSON receipt, not the archive. Retain its **compressed**
   `size_bytes` and `checksum` independently. These are not the
   `release_sha256` tree digest or the `index_sha256` file digest.
   The archive ID uses the domain with dots replaced by dashes and a UTC
   timestamp to seconds. It is not a globally unique catalogue key.
   [Inspection and staging](go-backup-local.md) require the intended domain,
   ID and both compressed pins. Never substitute a checksum from an
   untrusted incoming file.

Exit 2 indicates invalid arguments. Exit 1 means the operation did not
produce a trustworthy receipt. A failure after rename, including a
directory sync or stdout failure, can leave a complete archive in place.
An interrupted cleanup can leave private data. Inspect the directory;
do not retry in place. Cancellation before commit is checked separately
from post-rename durability checks. No other site command gains a write
path.

```sh
go test -mod=readonly -race -count=1 ./internal/release ./internal/backupgo
go test -mod=readonly -race -count=1 -run '^TestSiteBackup' ./cmd/noust-go
```
