# Detached timed freeze decisions

`Evaluate` ports the read-only decisions from `Freeze.state`,
`list_freezes`, and `active_for` in Python Noust 4.3.0 at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`,
`src/noust/core/deploy_freeze.py`. It takes typed metadata and an
explicit clock. It does not attach to a queue, read local time, open
SQLite, validate operators, schedule anything, or grant permission to deploy.

- A lift always wins over time comparisons. This is a view of the supplied
  current records, not a historical reconstruction as of the input clock.
- A window is active at its start and inactive at its end. The visible
  list includes active and scheduled rows globally, sorted newest ID
  first; the history list includes all supplied rows in that order.
- Only active server rows and rows matching the given app exactly compete.
  The latest end wins, then app scope, then the highest ID. An absent end
  is Python's maximum UTC datetime so a finite end at that same timestamp
  ties. Offsets are compared as instants.
- A detached caller must supply a complete non-nil row slice, positive
  unique IDs, nonblank scope labels and UTC-representable microsecond times.
  Inverted intervals and more than 16,384 rows are refused; equal interval
  bounds are accepted as they can result from upstream second truncation.
  These input guards are preview constraints, not Python store errors.

This read path alone does not create or lift rows, implement deploy guards,
or provide audit or enforcement. All fixtures are synthetic.

Scope labels contain 1–253 UTF-8 bytes, with no whitespace or control
characters. They are compared byte-for-byte. Year 1, including Go's zero
`time.Time`, is valid in the typed API. A future input adapter must distinguish
a missing or null start or clock from an explicitly supplied year 1 value.

To regenerate all 27 synthetic cases from a checkout of the pinned Python
revision (no Python Noust installation required):

```sh
git show 7dc982b8e1c8e5a472e2a0d538187e491637cc4e:src/noust/core/deploy_freeze.py |
  python3 -ISB internal/freezeschedule/testdata/oracle.py |
  cmp - internal/freezeschedule/testdata/cases.json
go test -race ./internal/freezeschedule
```

## Detached creation and lift

`Calendar.PlanChange` implements the typed subset of the same pinned
core's `create` and `lift`. It runs without a store or a local clock.
Only a complete supplied catalog allows app-scoped creation; a nil scope
denotes the server. Reasons trim Python whitespace and count Unicode
code points (1–300). A finite end must be later than its UTC start and
at most 90 days later, before the timestamps are stored at whole-second
precision. Relative hours round to the nearest microsecond, ties to even.
The fixed fixture clock supplies both Python creation clock reads.

A lift returns the **previous** active/scheduled rows (newest first) and
produces updated history with lift time/actor. Exact ID overrides scope
when supplied; otherwise only that scope changes. No rows are physically
removed. `Replace` is a Go fixture composition, not an upstream endpoint:
lift one active/scheduled row and create its same-scope replacement with a
new ID. Both edits are proposed together and invalid replacement yields
no plan. The detached planner does not authorize, audit, persist or run
deployments. Raw timezone-less text, HTTP validation/error formatting,
production storage, app deletion, and audit integration are out of scope.

The independent fixture oracle invokes pinned Python create/lift and read
methods against an in-memory SQLite catalog with a fixed UTC clock. It
regenerates 52 complete steps (including eight explicitly composed
replacement steps), covering accepted or refused inputs, metadata,
history, and active freeze precedence:

```sh
git show 7dc982b8e1c8e5a472e2a0d538187e491637cc4e:src/noust/core/deploy_freeze.py |
  python3 -ISB internal/freezeschedule/testdata/manage_oracle.py |
  cmp - internal/freezeschedule/testdata/manage_cases.json
go test -race ./internal/freezeschedule ./internal/deployguard
```
