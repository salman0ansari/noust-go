# Scoped session conformance

The [lab test](../cmd/noust-go/scoped_session_linux_test.go) joins three
**test-only** components: a closed synthetic role graph, an in-memory
session store and the [service lifecycle simulator](go-service-lifecycle.md).
It does not replace the local viewer's authentication. There is no login,
network session, cookie, token file, host action or credential prompt.

## Run without an account or server

Use an ordinary Linux account, CGO and Go 1.23 on amd64 or arm64.

```sh
go test -race -shuffle=on -count=3 ./internal/scopesession
go test -race -count=1 -v -run '^TestScopedSessionLab$' ./cmd/noust-go
```

The test uses the checked-in [fictional accounts](../internal/accesssnapshot/testdata/profiles.sql)
only. It creates a private temporary policy fixture, closes it, sets mode
0400, pins its digest, and verifies unchanged bytes at the end.

1. A store binds one synthetic subject, service placement and permission.
   A viewer can read but cannot operate. A disabled account, another
   environment or a changed fixture pin cannot obtain that operator grant.
   A handle cannot cross stores, even with identical binding metadata.
2. The controller checks both the scope policy and the session before
   reserving a simulated action and again before accepting a scripted
   reply. Revocation between checks consumes the reservation **without**
   dispatch. The second valid family remains independent.
3. Concurrent checks can finish before a revocation or be denied. After
   revocation returns, new checks through any copy of that store must
   fail. This is not an account-wide revocation across separate stores.

The [component tests](../internal/scopesession/README.md) use private
clocks to check expiry before and after delayed validation, idle and
absolute deadlines, half-window rotation, capacity, cancellation and
concurrent revocation. There are two intentional differences from the
pinned Python traces: an exact idle deadline already denies access, and
a rotated predecessor is immediately unusable, without a grace window.

These tests assume identity is already established by fictional inputs.
They do not verify production login, network behavior, session persistence,
MFA, elevated privileges or real service execution.

The separate [owner and storage lab](go-owner-session.md) exercises a
digest-only metadata adapter, with the synthetic caller retaining its
opaque handles. That adapter is not connected to the viewer.
