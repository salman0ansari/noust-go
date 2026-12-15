# One-shot static delivery check (Linux)

`Fetch` makes one real, private HTTP/1.1 GET or HEAD of the selected
`/index.html`. Use it from a trusted local Go operator workflow after a
[reviewed static publication](../../docs/go-static-handoff.md). The
[check-local command](../../docs/go-local-release-check.md) prints only a
receipt. There is no viewer route, public address or browser preview.

```go
// Obtain the actual selected ID from the successful publication.
// Use both independently approved digests, not whatever is current.
approval := staticserve.Approval{
    Workspace: release.PrivateWorkspace{Root: ownedRoot},
    Current: selectedID, SHA256: reviewedTree, IndexSHA256: reviewedIndex,
}
receipt, err := releasepreview.Fetch(ctx, approval,
    netip.MustParseAddrPort("127.0.0.1:0"), releasepreview.Head)
```

On success, `Current`, `SHA256`, `IndexSHA256` and `IndexBytes` describe the
checked representation. `Get` additionally returns the verified bytes in
`Data`. Treat these as untrusted binary data, **not** as markup or terminal
text. Formatting redacts the result and JSON omits the payload. Never emit
the payload in a report. Every failure returns a zero result. No retry or
selection change is attempted.

## Why use TCP?

An in-memory response cannot establish the actual socket addresses, HTTP
framing or HEAD behavior. Only an ordinary Linux user can run this check.
The caller must opt into exactly `127.0.0.1:0`. The adapter pairs its own
two TCP endpoints, checks both directions and closes the listening socket
**before** issuing a per-exchange credential. A competing peer causes
refusal, not service. The credential travels only inside the request header
on that pair. No redirects, cookie jar, inherited tracing, proxy, DNS,
external handlers, access logs or executable content are involved.

The existing [staticserve](../staticserve/README.md) handler checks the
approved release, complete tree, root identity and index on each read.
The client checks the attachment and digest headers, bounds the header
read to 4 KiB and the index to 16 MiB, rejects trailing data and rehashes
GET bytes. The authenticated HEAD response supplies length and digests;
the client receives no index body. Only one operation per process is
admitted. Socket setup and request headers have 2-second limits; the
10-second operation budget also honors earlier cancellation. Connections
close and the handler finishes before return. Filesystem calls already in
progress can delay cancellation; use only a trusted local filesystem.

No nested assets, navigation, application scripts, persistent listener,
TLS provisioning, production authentication or deployment are provided.
This is a point-in-time check, not protection against a hostile owner or
a privileged observer of loopback traffic.

## Reproduce

```sh
go test -mod=readonly -race -count=1 -v ./internal/releasepreview
```

The tests use a private temporary workspace, independently computed pins,
the native release init/review and rollback command entry points, and the
typed publish and fetch APIs. They cover changes in selection and bytes,
request and response bounds, cancellation, and open socket descriptors
before and after success and refusal. No live app or host service is used.
