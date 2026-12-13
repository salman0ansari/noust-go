# Review a synthetic static site without installing it

`noust-go site plan-local` is a **read-only Linux dry run** for a selected
release in a disposable Go workspace. It returns one JSON object, including
a restricted Nginx server block as text. No output file is accepted. Nothing
is installed, activated, executed or served. Do not use a real Noust
installation or copy this text into Nginx.

For a recorded owner instead of caller-declared IDs, [review and verify
a registration with a selected release](go-bound-site.md). Those commands
check two private roots and never render an Nginx plan.

## Try the pinned example

Follow the [private handoff example](go-static-handoff.md#try-it-with-two-known-artifacts)
through the **first** selection and inspection only. Keep `$bin`, `$root`
and the actual `first_id` in that shell. Only use the example tree containing
the single file `index.html` with the five bytes `first` and no newline. The
second digest below is the file hash, not the release tree hash.

```sh
"$bin" site plan-local --root "$root" \
  --current "${first_id:?set the verified first selection ID}" \
  --sha256 30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18 \
  --index-sha256 a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e \
  --domain demo.example.test --project-id 11 --environment-id 111
```

Expect `preview_only: true`, `local_only: true`, `directory: "."` and
`root: "/__noust_preview__/sites/demo.example.test/current"`. Neither
this substitute path nor the `listen` field is used by the command.
The actual path, private seals and index contents stay out of the report.
After the next selection, the old request fails rather than silently
planning against different content. Explicitly review any new pins.

## What is verified

* Give exactly one separate value per flag. Supply a clean absolute
  release root, the real selection ID and two independently checked
  lowercase SHA-256 values. The CLI reopens the existing marked private
  root, takes the release lock and checks the recorded successful receipt,
  selected tree and nonempty root index. It does not read a live database,
  contact DNS, parse config, or start a listener.
* The lowercase ASCII `.test` name and project/environment IDs are
  **caller declarations**. Each ID is a decimal integer from 1 through
  9,007,199,254,740,991, without leading zeros. The report says
  `scope_source: "caller_declaration"`. No account, DNS control or
  relationship between a real tenant and the workspace is established.
* The command requests the root index explicitly. It does not discover
  nested sites. The [plan digest](../internal/siteplan/README.md) covers
  the declared scope, release ID, index choice and rendered text. The
  artifact digests are separate. This is a point-in-time check, not an
  authorization, reservation or signature.
* Invalid arguments return exit 2. A busy, unsafe, missing, stale,
  corrupted or unconfirmed selection, a digest mismatch or interrupted
  read returns exit 1. No plan is emitted on these refusals. Discard any
  incomplete output after a write failure.

## Verify from source

```sh
go test -mod=readonly -race -count=1 -v -run '^TestSitePlan' ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/siteplan
```

Use an ordinary Linux user and check that the local workspace test passes
rather than skips. The [loopback test](go-static-preview.md) is separate:
this CLI has no preview credentials, HTTP handler or network operation.
