# Deterministic synthetic v16 → v18 copy reference

This fixture exists only to evaluate an additional offline migration compatibility
case. The published Go CLI proof is still v17-only; this reference neither
runs a Go migration nor broadens any source allowlist.

The fixed fixture contains the static label `migrating.example.test`, owners
`sample/migration/staging`, one alias, the tag `violet`, and one inert review
record. It contains no account, login, credentials, install state or real
deployment data. No paths or action text in the fixture are opened or run.

- Source Python commit: `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
- Verified 1,687-file Python source-set digest:
  `a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52`.
- Trusted `v16.sql` SHA-256:
  `3b5fd67c4f7753e02d4c2bfa2049aacab32bf07da3e9a932f826dd28054d40da`.
- Developer oracle SHA-256:
  `f90f78edf83099a03f2c8730dbc486430a0b8ac8ddc5bc5b0b1c5d11ef93f7d8`.
- CPython 3.12.16 / SQLite 3.53.1. Raw rollback-header v16 is 1,474,560
  bytes, SHA-256 `e942a2f83a0321d23df8f571f0bf0bb2660a57efd9c6af15af8144b1bff75166`.
- Gzip bytes SHA-256 `2d82fff6ddeab7886904807910b5a39ff7fed273fe8b6a537fd796beea721217`;
  expected JSON SHA-256 `e0146b0cbef68fec857d4d24b0b5f396d3d2f8009b27a483ac366c3a378fc671`.

Reproduction starts with the exact v16 schema and inserts fixed fixture
rows in one isolated `:memory:` connection. Preserve the v16 SQLite
serialization before any migration. Deserialize into a fresh memory
connection, then run the pinned `NoustStore._run_migrations(16)`. The
test adapter observes the already-committed v17 schema before entering the
upstream v18 migration and delegates the actual SQL unchanged. The
reference process short-circuits the host store constructor and refuses
filesystem writes, non-memory databases, subprocesses and sockets.

Expect 222 → 224 → 264 catalogue objects. The v17 step adds empty
`account_dashboards` and `installed_software`, with recorded defaults and FK
rules; v18 adds its six nullable approval fields. Ownership, domain and tag
rows, and the inert approval row, must survive unchanged. Check
`foreign_key_check` and `integrity_check` at all three checkpoints. Canonical
schema hashes use sorted, NUL-separated (`type`, `name`, `tbl_name`, `sql`)
fields; both v17 and v18 reproduce the already verified v17-seeded proof.
Logical migration versions must advance 16→17→18. The existing v16
timestamp remains fixed; new wall-clock timestamps are checked as valid
datetimes and deliberately not compared as constant values. Two independent
developer runs separated by one second produced byte-identical gzip and
semantic JSON. This is not an arbitrary SQLite import, production
compatibility, historical approval execution, or in-place migration proof.
