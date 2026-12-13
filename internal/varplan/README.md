# Variable binding preview

`varplan.Preview(subject, fixture)` plans **names, sources and audiences**
for one synthetic application. It does not accept variable contents, raw
templates, secret paths or digests. It performs no file, environment, database,
provider, peer or network lookups. No write or runtime endpoint is attached.

## Precedence

1. Start with the declared file names, each a literal for both audiences.
   Stored metadata for a non-build variable matters only if that name is
   present. A build-only row with material takes priority over a file name
   and may introduce a name absent from the file. A build row without
   material is skipped; it does not mask a file name.
2. `Desired` is the complete replacement set. Missing prior names are
   reported as removed. A nonempty audience override wins over the previous
   audience, which wins over the default `both`. A shared declaration's
   audience never replaces the consuming application's audience. A build-only
   binding requires a build.
3. `Literal` is an opaque replacement. `Reference` follows one exact
   `(scope, owner, name)` at a time. There is **no automatic injection or
   fallback**: a missing environment binding is not satisfied by a project
   binding with the same name. `app` references deployment fields, not
   neighboring variables. Only field availability is supplied.
4. `Retain` is an explicit assertion that the prior binding is unchanged.
   As in the upstream editor, its original expression is carried forward
   without traversing it, even when a shared name has since disappeared.
   A newly requested reference must resolve. This is not a deploy refresh,
   an equality test or a claim that retained references will still resolve.

The result is sorted by application variable name. `Trace` preserves the
ordered source chain; an opaque literal or retained binding has no trace.
`Rows` names variables needing app metadata (references or non-default
audience). `Runtime` excludes build-only names; `HideFromBuild` is the
runtime-only subset. These are placement decisions, not a rendered
environment, change-by-value report or permission to read anything.

## Input boundary

Use independently authorized, complete synthetic declarations. The subject
and fixture must match, including a canonical lowercase `.test` domain.
Positive IDs must fit exactly through 2⁵³−1. Team and project memberships
are present together; an environment requires its project. Zero means
missing membership. Server variables alone have owner zero. Supply explicit
empty slices for confirmed absence; only overrides are optional.

The planner accepts POSIX identifiers up to 128 ASCII bytes, at most 500
variables per shared scope and 500 per app set, and up to six shared links
plus an optional terminal app field. Same-scope duplicates and mismatched
owners fail even on unused declarations. Shared chains are traversed only
when requested. Missing sources, cycles, unknown fields and conflicting
metadata produce fixed errors and no partial plan. Use only synthetic names;
the projection does not detect private information encoded in identifiers.

Intentionally narrower than the Python editor: no mixed/escaped expressions,
preview-variable store, peer references, provider references or reserved
deployment names as app entries. No legacy pass-through of reserved names.
The caller, not this package, must determine unchanged bindings. This is a
typed contract, not a decoder for untrusted requests.

## Reference

Pinned Noust `7dc982b8`: `core/variables/{model,resolver,expressions,placement}.py`
and `deployers/helpers/env_variables.py` under `src/noust/`. The
[mixed fixture](testdata/precedence.json) projects the upstream
`read_environment`, `plan_environment` and `rows_for` results from inert
adapters, retaining only metadata. It covers a build override, a stale row,
an unchanged reference and an explicit project → environment → app chain.
Run `go test -race ./internal/varplan` for the native checks.
