# Static preview conformance

Check a **disposable fixture**, not a live site. Nothing here starts Nginx,
installs a configuration, registers a route in the console, or exposes
an application to a browser.

## Run it

Use an ordinary Linux amd64/arm64 account with CGO, a writable private
scratch area under `/tmp`, and local loopback available. After the
[Go build prerequisites](GO.md), run these from the source root:

```sh
TMPDIR=/tmp go test -mod=readonly -race -count=1 -v -run '^TestStaticPreview$' ./cmd/noust-go
go test -mod=readonly -race -count=1 ./internal/siteplan ./internal/staticserve
```

Look for **PASS: TestStaticPreview**, not SKIP. The test supplies its own
archives, workspace, synthetic role records and loopback requests. It
needs no real database, backup, credentials or installed web server.

## What a pass means

1. The [recovery fixture](go-static-recovery.md) pins and stages a
   one-file archive for `static.example.test`. The staged ID, verified
   root index and declared project/environment become the inputs to
   [siteplan](../internal/siteplan). The test rejects a different owner.
2. The site plan produces **text only** with a synthetic document root.
   Its digest covers the declared release and the plan, not the bytes of
   the actual tree. The fixture separately checks a scoped policy decision,
   selects its verified private stage and compares the real selection,
   tree digest and index digest to the original receipt.
3. The [index handler](../internal/staticserve/README.md) uses a dedicated
   ephemeral loopback test socket, never the template's port. An unsigned
   GET returns 403. A fresh, private per-preview capability permits GET of
   the literal `first` and HEAD with matching digests and no body. The
   response is an inert, no-store attachment, not executable HTML.
4. A second verified selection changes the plan digest, even though the
   Nginx text is unchanged. The first plan no longer verifies against
   the second release. A stale authorized GET returns an empty 409
   and revokes that preview. A new, separately approved preview verifies
   `second` with GET and HEAD. Reading leaves the selection unchanged.

The test exercises a native handler and HTTP client, **not** the Nginx
rendering. No server binary processes that output. The template follows
a restricted subset of upstream static routing and is not a production
configuration. The handler only reads the selected root index; it does
not implement asset routing, SPA fallback, compression or TLS. The scoped
decision is a test case, not account authentication. Existing HTTP
coverage and the cutover gate do not change.
