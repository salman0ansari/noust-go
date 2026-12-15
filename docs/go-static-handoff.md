# Review, promote and roll back a local static fixture

The Linux CLI writes to a **new disposable workspace**, not a Noust
installation. It verifies a prebuilt tree, selects a private copy and
records the successful selection. It has no build step, listener, DNS
lookup, hook, service change, database, credential or account integration.
“Publish” here only changes a relative link inside this private directory.
Do not point a web server at it or supply untrusted content.

## Try it with two known artifacts

[Build the native executable](GO.md#build-and-verify) and keep `$bin` in
that shell. Use an ordinary user, a local filesystem and disjoint paths.
These commands intentionally use only synthetic, prebuilt bytes. The
optional [manifest preview](go-manifest.md) is a separate dry run: it
cannot authorize a publication or choose a source path.

```sh
umask 077
work=$(mktemp -d)
root="$work/app"
src="$work/dist"
mkdir -m 700 "$src"
printf '%s' first > "$src/index.html"
"$bin" release init --root "$root"
"$bin" release review-local --root "$root" --source "$src" > "$work/first.json"
cat "$work/first.json"
```

Check `local_only: true`, an empty `expected_current`, and the **tree**
digest below. It is not the digest of the file alone. These pins are for
exactly the filenames and bytes shown here, with no trailing newline.
For another artifact, inspect its contents and independently check its
digest using the [tree format and limits](../internal/release/README.md#what-is-checked).
Never blindly pipe a review into a publish.

```sh
"$bin" release publish-local --root "$root" --source "$src" \
  --sha256 30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18 \
  --review - < "$work/first.json"
"$bin" release inspect-local --root "$root"
```

Save the returned `current` as `first_id`. Inspection reopens the marked
workspace, checks the selected receipt and verifies the tree and a
nonempty index response in memory. It does not display the index.

```sh
printf '%s' second > "$src/index.html"
"$bin" release review-local --root "$root" --source "$src" > "$work/second.json"
cat "$work/second.json"
```

Check that `expected_current` is the first ID and the digest matches this
second tree, then publish. Save the new `current` as `second_id`.

```sh
"$bin" release publish-local --root "$root" --source "$src" \
  --sha256 0070a7517901f6f1418b26aca976b2f811ee0cc029d017a9230a80d977d20225 \
  --review - < "$work/second.json"
"$bin" release inspect-local --root "$root"
```

Use the two actual IDs in the same shell. Rollback rejects a stale current,
a newer target and a target without a recorded successful selection.

```sh
"$bin" release rollback-local --root "$root" \
  --expect "${second_id:?set the second current ID}" --id "${first_id:?set the first current ID}"
"$bin" release inspect-local --root "$root"
```

The final proof must report the first ID and tree digest. There is no
pruning or automatic deletion. Keep review files private and outside
the source and workspace.

## What the CLI checks

* `review-local` binds a source path, optional commit label, private root,
  existing inventory, selection, tree digest and index digest. Supply the
  same source and optional `--commit` label in both commands. The label is
  not fetched or authenticated. The seal is a root-local consistency check,
  not a signature, credential or trust boundary against the owning user.
* `publish-local` requires the exact single JSON report on stdin (at most
  1,024 bytes, one optional trailing LF). It rejects changed or ambiguous
  input. Reformatting or editing the JSON invalidates it. The CLI never
  infers a destination or a command from stdin. It checks the seal, pins,
  current fallback and copied tree under one exclusive lease. A stale or
  changed plan requires a new review.
* A failed verification cannot grant a successful selection receipt.
  A stage may remain unselected. Inspect before retrying after any error,
  especially a failed stdout write. Exit 1 means runtime refusal or failure;
  exit 2 means bad arguments. Normal commands fail closed while an
  interrupted selection is pending.
* The [controller](go-control-plane.md) classifies the explicit rollback
  against the private inventory. The local switch journal is separate
  from production deployment history. There is no live health service,
  schema transition, production authorization or remote operation.

## After process death during selection

Run `"$bin" release recover-local --root "$root"` from a new process. A
prepared journal restores the prior verified selection (or an empty
fixture). A durable positive gate completes the selected artifact's
receipt. Use `inspect-local` after successful recovery; rerunning recovery
on the same clean workspace returns `none`. Do not delete a journal or
guess which link to select. Corruption, interruptions during the
earlier staging copy, and power loss are not guaranteed recoverable.
[Exclusive lock, journal boundaries and acceptance tests](go-release-recovery.md).

## Reproduce the separate conformance test

Run as an unprivileged Linux user with loopback available:

```sh
go test -mod=readonly -race -count=1 -run '^TestStaticHandoff$' -v ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/release ./internal/manifest
```

Only the first **test** creates an ephemeral loopback server. A fixed
synthetic placement exercises a scoped permission grant, sibling isolation
and revocation. A single application in YAML is validated and planned
against an empty inventory. The fixture supplies both artifacts separately;
no URL is fetched. The test reads the exact strings `first`, `second`,
`second` after reopening the workspace, then `first` after rollback. It
rejects missing authentication, wrong host, wrong method and wrong path.
It never serves user input. The test is not an HTTP deployment route,
an account login or a live server migration.

For explicit foreground process ownership without deployment, see
[the separate private release supervisor](go-static-supervisor.md).
