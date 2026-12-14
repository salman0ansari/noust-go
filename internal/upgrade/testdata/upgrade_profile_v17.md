# Synthetic v17 owner-profile oracle

Developer/test-only proof for `snapshot upgrade-copy --profile
synthetic-v17-owners`. These inputs are not accepted Go runtime fixtures
until the separate native implementation and executable proof pass. They
contain only reserved synthetic owners. None contains an app, account,
credential, token, role, membership, grant, setting, creator, or other
application data. Python is used only to establish the reference.

| Case | Teams / projects / environments | SQLite page | Exact SHA-256 of raw v17 |
| --- | --- | ---: | --- |
| compact | 1 / 2 / 3 | 4096 | `8ac1b841e89d2500558ac7c0b15769f0ab39aadc10b3850b57c31ae1d60690e3` |
| full | 4 / 12 / 24 | 2048 | `c15136326348e5aa1caf8e7612e93e16da526149dac0b65935a0d0c7a55d489a` |
| missing-production | 1 / 2 / 3 | 4096 | `881a52964058ba6bd3c1f7bf0205f96fd854c82908ba3dfbdede954b31ae1d18` |

Each case starts from an independently initialized in-memory v16 store.
The source is the existing trusted `v16.sql` at SHA-256
`3b5fd67c4f7753e02d4c2bfa2049aacab32bf07da3e9a932f826dd28054d40da`.
Use pins from the publicly accepted Go fixture tree
`0d2cb23add33250096d465921fcbd4947a895f44`. Each source contains
noncontiguous positive synthetic IDs, fixed fractional REAL timestamps,
exact original ledger timestamps [16,17], and exactly the three
sequence rows. Sequence headroom is preserved, not recomputed from max IDs.
The full case also exercises the upper graph cardinalities, multiple
team-scoped projects with the same slug, environment-scoped duplicates
under different projects, reverse insertion, and a different page layout.
The negative has canonical schema, valid FK and ledger, and no other
populated tables, but lacks the required `production` environment for one
project; it intentionally has no v18 result in the receipt.

Reference: pinned Noust Python
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, 1,687-file source-set
digest `a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52`,
CPython 3.12.16 and SQLite 3.53.1. The guarded developer adapter refuses file
writes, non-memory database connections, network, and subprocesses. It uses
the original v16→v17 migration within its original DDL transaction and
fixes the historical [16,17] ledger timestamps for the synthetic input.
For each eligible case, a fresh memory connection deserializes the exact
input and runs the actual `NoustStore._run_migrations(17)`. Both eligible
graphs, their links, NULL creators, timestamps, sequence values, and old
ledger timestamps persist unchanged; only schema v18 is appended.
Foreign keys and integrity pass, and inventories should be empty in the
native read-back. Neither a physical v18 image comparison nor a native
process execution is claimed.

Full catalogue hashes use `type,name,tbl_name,COALESCE(sql,'')`,
sorted by type and name, NUL-delimited for each field, including implicit
indexes. V17 has 347 objects,
`624776d9258b28e5332caaa80ac48106cc556febe6da91f2c17f28ef829a44ab`.
V18 has 405,
`5e3307c236aca318dbc9bfa5762eee17a07d3689c2d1a90aa763d165553bcede`.
The receipt records each object's complete catalogue fingerprint, exact
graph, sequence/ledger rows, and total count of other empty tables.
The rollback header, page count and change counter are checked before a
source is retained. Two independent runs produce byte-identical gzip
fixtures and `upgrade_profile_v17.expected.json` (SHA-256
`b7b3742854ffd2bb8b9bf601d4c4d641efa60c24c55d0e4d47b2e123057a1e8c`).
Developer script SHA-256
`64b4e8dd247cbb084e1263af132860c56d90365e12558d8720f79752605d7ddf`.

These synthetic fixtures prove logical eligibility and logical expected
migration behavior. They do not sanitize arbitrary SQLite files or prove
anything about inactive bytes in external snapshots.
