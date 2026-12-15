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

This is not a port of schedule creation, lift mutations, deploy guard
decisions, audit or enforcement. All fixtures are synthetic.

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
