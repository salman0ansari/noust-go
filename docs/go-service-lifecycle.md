# Service lifecycle conformance

This is a **test of manager behavior**, not a service command. It joins the
synthetic role and ownership graph to an in-memory controller. There is no
service manager connection, host discovery, command runner, configuration
writer or network listener. It neither grants access to production nor
changes the [recorded service report](go-recorded-services.md).

## Run on an unprivileged Linux workstation

Use the [Go build prerequisites](GO.md#build-and-verify) with CGO on Linux
amd64 or arm64. Do not supply a snapshot, a login or service configuration.

```sh
go test -race -count=1 ./internal/accesssnapshot ./internal/servicecontrol
go test -race -count=1 -v -run '^TestServiceLifecycleLab$' ./cmd/noust-go
```

The [integration test](../cmd/noust-go/service_lifecycle_linux_test.go)
uses only the [checked-in synthetic profiles](../internal/accesssnapshot/testdata/profiles.sql)
with their schema and role seeds. It creates an owner-private SQLite fixture,
closes it, sets mode 0400 and pins its bytes. The scope is one linked
service in one application, environment, project and team. Every admission
and resolution separately checks the pinned graph. This proves policy
decisions under a fictional subject, not that a caller has authenticated.

## What the test checks

1. A viewer can inspect but not request an operation. An environment
   operator can operate in that environment, not a sibling one. A disabled
   subject, mismatched service name or another team's valid decision cannot
   cross the target boundary. Losing the policy pin consumes the reservation
   before any simulated action.
2. A negative enable reply can still change the saved flag, matching the
   manager's bookkeeping. The decision remains **refused**. A separate
   scripted observation reports activity and boot state independently
   instead of copying those saved fields.
3. A lost restart reply yields **unknown**, not success, failure or a
   rollback. New operations are blocked. Partial diagnostics cannot clear
   the block. A complete observation advances the generation without
   retrying anything. A previous decision remains stale.
4. Only a newly checked restart can then be confirmed. It refreshes
   eligible settings while build and health changes remain pending.
   A subsequent negative stop may record inactivity; it is not reported
   as successful, and the next observation can disagree.
5. The pinned fixture stays byte-identical with no sidecars. The controller
   and its uncertainty barrier are process-local. This test does not
   establish crash recovery, durable lifecycle state or OS behavior.

The [component notes](../internal/servicecontrol/README.md) explain the
Python comparison and the conservative handling of negative or lost replies.
The pinned matrix is tested separately by `TestPinnedManagerProjection`.
Unlike the Python HTTP wrapper, this model does not treat every normal
return as confirmation. No lifecycle route, CLI action or automatic retry
is enabled.
