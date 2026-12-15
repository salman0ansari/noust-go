# Verified index preview (Linux)

This is an internal, read-only HTTP handler for an operator's
[disposable static workspace](../release/README.md). It is **not** a web
host, public deployment, browser renderer or snapshot viewer route. It
does not start a server, connect to a host, manage accounts or change the
selected release. The separate [release check](../../docs/go-local-release-check.md)
uses it for one private GET or HEAD.

## Reproduce

As an ordinary Linux user with ephemeral loopback available:

```sh
go test -mod=readonly -race -count=1 -v ./internal/staticserve
```

Within this package only [the tests](preview_linux_test.go) open a socket.
The loopback test
checks exact synthetic bytes: **first → second → second after reopening →
first after rollback**. Test setup performs the publications and rollback,
not the handler. The [boundary tests](boundaries_linux_test.go) exercise
changed files, links, replaced roots, stale credentials, alternate host
or path forms and cross-app isolation in memory.

## Contract for a trusted caller

* Use one dedicated, unprivileged literal loopback endpoint per preview.
  Never install this on a viewer origin, behind a proxy, under a path-cleaning
  mux or alongside other application handlers. The handler requires the
  actual local TCP address, peer and HTTP Host to match. The test server
  uses timeouts, header limits and disables the automatic OPTIONS handler.
* Pass `New` the explicit private workspace, actual selected ID, independently
  approved tree SHA-256 and index SHA-256, and exact endpoint. Do not infer
  approval from a manifest or silently accept whatever is current. A fresh
  random capability is scoped to each preview, even with identical bytes.
  It is not a Noust login or an account authorization mechanism.
* Only a trusted local operator may hold the preview or call `Authorize`.
  Use a direct HTTP client with no proxy, cookie jar, redirects or request
  tracing. The issuer checks the outbound URL and headers; it cannot
  enforce transport settings or prevent forwarding an already signed
  request. Keep credentials out of URLs, logs, persisted state and errors.
  Close the preview and its dedicated listener when done.
* Only HTTP/1.1 GET and HEAD for the literal paths `/` and `/index.html`
  are accepted. No query, escapes, body, range, cookies, browser-origin
  headers, conditional requests or directory traversal. Nothing in the URI
  is translated to a file path. Nested assets are not exposed.
* Both methods verify the root identity, current selection, successful
  receipt, full tree and index via `PrivateWorkspace.VerifiedIndex`.
  Even HEAD verifies the content before returning metadata. GET returns
  an inert octet-stream attachment with no-store, nosniff and sandbox
  protections. `Repr-Digest` identifies the index; `X-Noust-Tree-SHA256`
  identifies the complete static tree. There is no HTML rendering or cache.
* Failures have empty bodies. Denied requests return 403. One scan/write
  per preview is permitted at a time; overlap returns 503. Observing an
  unverifiable selection returns 409 and revokes that preview, including
  when an independent operator holds the workspace lock. Reopen explicitly
  after inspection. There is no polling: a switch away and back between
  reads is not observed. Already verified bytes can finish writing during
  a later switch or close. This is not isolation from a malicious owner.
