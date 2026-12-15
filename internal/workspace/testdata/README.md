# Offline workspace impact reference

The oracle uses Noust 4.3.0 at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. Based on Noust,
Copyright (c) 2024–2026 Yago López Prado, AGPL-3.0-or-later; see LICENSE
and NOTICE. Python and its dependencies are only for these developer checks.

From a trusted checkout with the pinned Python sources and dependencies:

```sh
git --no-lazy-fetch --no-replace-objects show \
  7dc982b8e1c8e5a472e2a0d538187e491637cc4e:tests/support/workspaces.py |
  python3 -IB internal/workspace/testdata/impact_oracle.py src |
  cmp - internal/workspace/testdata/impact.json
```

The script checks SHA-256 of the fixture and Python workspace detector,
registry, Node and Next detectors, package-manager selector, and watch
matcher. The upstream Turborepo fixture is materialized only in a virtual
filesystem. The script directly uses Python's workspace and watch functions.
It bypasses deployer constructors, which are not safe to run against host
state: it evaluates their detector methods with the virtual paths instead.
The oracle supplies a fictional hostname and blocks writes, network,
subprocesses and database opens. The fixture's build command and package
script/dependency values are never emitted or run.

The 12 cases cover the pnpm/Turborepo two-app/three-library fixture, plain
pnpm, direct and transitive dependencies, development/peer/optional edges,
cycles and self-dependencies, pure libraries, Next configuration detection,
ordered multi-path evidence, root lock/config marker names, unrelated files
and subtree boundaries. The checked-in output has **only** the metadata and
the decisions needed for comparison. Go tests compare the full typed report,
not Python's build array, validation wording or deployment behavior.
Go input adapter checks, negative tests, and native CLI checks are separate.

This subset compares supplied paths to locally declared workspaces. It
does not fetch repository metadata, inspect Git, guess missing changed
paths, build apps, test a real installation, contact a server, or claim
parity for Python's full cross-language registry or workspace creation.
