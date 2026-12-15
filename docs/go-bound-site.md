# Verify a static registration and a private release together

A registration under the wrong team can look plausible. So can the
right domain with yesterday's files. Use `site review-local` to record
the **exact** pair you intend, then `site verify-local` to check both
again. Neither command writes to either workspace, serves content or
deploys an application.

## Run the five-byte rehearsal

[Build the native CLI](GO.md#build-and-verify) as an unprivileged Linux
user and keep `$bin` set. This shell example uses `jq` only to read
known JSON fields. Setup creates a [synthetic static registration](go-static-app-demo.md)
and makes the first [private release selection](go-static-handoff.md) in
a **different** directory. The app has no source or path. The artifact
contains only `index.html` with the five bytes `first`, no newline.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d)
  demo="$lab/inventory"
  root="$lab/releases"
  src="$lab/source"
  mkdir -m 700 "$src"
  printf '%s' first > "$src/index.html"

  # A new demo includes east/shop/production as a synthetic label.
  "$bin" snapshot demo --root "$demo" --profile static > "$lab/demo.json"
  seed=$(jq -er 'select(.demo and .profile == "static") | .sha256' "$lab/demo.json")
  "$bin" snapshot edit --root "$demo" --expect "$seed" -- \
    app create shop.example.test --type static \
    --team east --project shop --environment production > "$lab/app.json"
  generation=$(jq -er 'select(.result.deployed == false) | .sha256' "$lab/app.json")

  # The first digest pins the tree; the second pins the file alone.
  tree=30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18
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
  NOUST_DATA_DIR="$demo" "$bin" list --json
)
```

Look for `verified: true`, `index_bytes: 5`, the selected ID, both
artifact digests and the expected registration. The separate listing still
says **Not deployed**, with `healthy: null`. This proves the reviewed
registration and selection were observed together, not that a site
points to those bytes or is reachable. Checking another pair is permitted:
the review is a record of a choice, not an exclusive assignment.

For a separate write to a **new private directory**, follow the
[offline backup example](go-site-backup.md). Neither review nor
verification creates an archive.

## Use the review safely

* Supply two distinct, non-overlapping owner-private directories with
  absolute, clean paths and no symlinks in their paths. The static root must
  be a dedicated `--profile static` demo. The release must already have a
  verified, selected, receipt-backed tree. Imported databases and the
  project-only demo cannot substitute for either root.
* Repeat all ten options on both commands. Use the exact lowercase
  registered primary under `.test` and its three canonical owner slugs.
  Check the active inventory SHA, actual selected ID, independent tree
  SHA and index SHA. Do not use an ID forecast, infer the target from
  a manifest, or automatically replace rejected inputs with newer pins.
* Save review JSON privately **outside both roots**. It contains the
  synthetic selectors, pins, byte count and a workspace-local consistency
  tag. It omits raw paths, internal directory identities, keys and content.
  Use the unchanged compact JSON on stdin with `--review -` (2 KiB max,
  optional final LF). Do not reformat, concatenate or edit the review.
  The final verification receipt omits the tag and cannot itself be replayed.
* Verification reads the input before locking, then takes the static
  directory lock first and the release lock second. Both are nonblocking.
  It checks the complete owner graph and stored primary, the selected
  release receipt, the entire tree and the index in memory. The inventory
  and observed root identities are checked again before success.
* A changed inventory, an extra release stage, or a changed selection
  requires a new review. **Review again after rollback**, including when
  the restored IDs and bytes match. The tag also covers observed filesystem
  identities and change times. It cannot detect restoration of an identical
  filesystem snapshot, or protect against a hostile owner holding the key.
* Exit 2 means bad command-line syntax; exit 1 means the review could not
  be read, confirmed or written. On failure inspect both roots before
  retrying. Only accept complete output with exit 0. Keep the approved
  review separately if you will need another verification.

This is a point-in-time check, **not** a transaction across two stores,
an account authorization, a signature from a publisher, or permission to
deploy. It does not run a build, alter routing, invoke Nginx, use the
network or start a listener. The [one-request local delivery check](go-local-release-check.md)
remains a separate opt-in operation.

## Reproduce the tests

```sh
go test -mod=readonly -race -count=1 -run '^TestSite' ./internal/edit ./internal/release ./cmd/noust-go
```

Tests cover two registrations and two releases, locks, alias and swap
refusals, changes to either selection, ordinary rollback and fresh review,
strict parsing, damaged metadata and unchanged file fingerprints.
