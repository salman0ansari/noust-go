# Check a reviewed static release over loopback

Run this as an ordinary Linux user on a trusted local filesystem. This
is a **one-request delivery check**, not a server to open in a browser.
Unlike `release inspect-local`, which reads and verifies the current
selection in process, `check-local` requires three independent inputs:
the expected selected ID, the reviewed tree digest and the reviewed
`index.html` digest. It also requires explicit permission to use an
ephemeral private TCP pair: `--bind 127.0.0.1:0`.

To [verify a recorded owner and release together](go-bound-site.md)
without a socket, use `site review-local` and `site verify-local`. This
one-request check verifies delivery only, not the registration.

## Try it

Use [the two-release rehearsal](go-static-handoff.md) to build the
binary, prepare a new disposable workspace, review the synthetic bytes
and publish exactly `first` (five bytes, no newline). Keep `$bin`, `$root`
and the actual published `$first_id` in the same shell. Do not use a plan
forecast or take the digests from an unchecked current selection.

```sh
"$bin" release check-local --root "$root" --current "${first_id:?set first current ID}" \
  --sha256 30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18 \
  --index-sha256 a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e \
  --bind 127.0.0.1:0
```

Expect a single JSON object with `local_only: true`, `method: "GET"`,
`current`, `sha256`, `index_sha256` and `index_bytes: 5`. Neither the page,
private paths, socket address nor the per-request credential is printed.
GET verifies the exact delivered bytes. Add `--head` for the header-only
round trip: the handler still verifies the release and reads the index,
but the client checks the digest headers and receives **no body**.

After publishing the second reviewed artifact, the first command must
refuse the stale ID. Check the six bytes of `second` instead:

```sh
"$bin" release check-local --root "$root" --current "${second_id:?set second current ID}" \
  --sha256 0070a7517901f6f1418b26aca976b2f811ee0cc029d017a9230a80d977d20225 \
  --index-sha256 16367aacb67a4a017c8da8ab95682ccb390863780f7114dda0a0e0c55644c7c4 \
  --bind 127.0.0.1:0 --head
```

Follow the rehearsal's explicit rollback. The first check should pass
again, while the second now refuses. No check changes the selection.
Exit 2 means invalid arguments. Exit 1 means runtime refusal or failure,
including busy or inconsistent files, a stale selection, cancellation,
unavailable loopback or failed output. Inspect before trying again.

## Boundaries

Only the approved root index is checked, not linked pages, nested assets
or application behavior. The [adapter](../internal/releasepreview/README.md)
closes the listener before generating a one-use request credential, uses
a direct paired HTTP/1.1 connection and waits for cleanup. It will not
follow redirects, use a proxy, render content, contact a configured site,
start the snapshot viewer or install a service. The 10-second budget
cannot interrupt an already blocked filesystem call. Keep source and
workspace private: this does not protect against malicious local owners
or privileged capture of loopback traffic.

To run the checks without a deployed application:

```sh
go test -mod=readonly -race -count=1 -run '^TestReleaseCheck' ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/releasepreview
```
