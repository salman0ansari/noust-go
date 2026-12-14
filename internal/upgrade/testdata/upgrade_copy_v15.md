# Fixed zero-account v15 snapshot copy feasibility

This test seed is not a new input accepted by the Noust Go CLI. It is exactly
one synthetic plain-role fixture whose original v15 bytes and expected
logical result are independently reproducible. No account, binding, app,
custom role, real host policy, key, token or login data is used. Nothing
runs from the fixture.

- Python reference: Noust `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`,
  1,687-file source-set SHA-256
  `a48ea9017e8180b7224937391de33c1b6b279f342edf455ce204ad66d60f0f52`.
- Trusted existing plain-role trial and v16 SQL pins are recorded in the
  JSON, from the source tree `eb3ef6bec093c994c90c57ae058fc1ab40c9da36`.
- CPython 3.12.16, SQLite 3.53.1. Raw v15 image: 1,335,296 bytes, 4 KiB
  page size, consistent SQLite change counter and page count, rollback
  format. Source SHA-256
  `d0be571eeea6a644709ae929266582926f140ae42e6412e63cf60dd76d999a59`.
- Gzip SHA-256 `e00a27f2db3fa020cfbbecc714ba05e09b331b8da413370bdba84e7bfa2cd73a`;
  JSON SHA-256 `585ad211431bd089d4150d2c9a9a4d1d9a4a04019f238da636a3c447ec9df3f4`.
- Developer generator (private test-only) SHA-256
  `77a1585cd9b2050393d2f8a7cf111cf2ea47012cd8c0bcde11f5138c198127b0`.

Reuse the published v15 rehearsal's exact pinned Python source guard,
`:memory:` adapter and 13→15 creation path. Normalize only synthetic
historical ledger stamps before serialization, preserving schema rowid
order and default owner records. Do not VACUUM/rebuild or stamp a newer
schema as v15. Open a separate `:memory:` target from those bytes, and
run the real `NoustStore._run_migrations(15)`. A test adapter avoids the
host constructor/singleton and reads the already-committed v16 and v17
stages before delegating the ensuing original migration function. The plain
policy seam is fixed to false and called exactly once. No live setting is
read, and the guarded developer process cannot write files, connect to
other databases or use processes/network.

At v15 there is no roles table. V16 generates the known six unassigned
roles; canonical full role rows, with unchanged creation and modification
times, hash to
`ff781fb45ca1b18114325afb2d4ff4d19b9373b400e0530ab554898f4730dd9f`
in v16, v17 and v18. Prove the full ledger 13,14,15 → 13,14,15,16,17,18,
the unchanged single synthetic ownership chain, empty apps/accounts/grants,
and all-catalogue 310→343→347→405 objects (including SQLite auto-indexes).
Foreign-key and integrity checks pass at all four stages; later wall
timestamps are checked for validity, not a predetermined value. Two
separate authenticated-source replays produced byte-identical raw inputs,
gzip and semantic JSON.

**Porting decision.** The value of a future Go test is crossing the real
offline publication boundary from a closed v15 input, since the in-memory
plain role migration is already tested. The existing inode/descriptor,
no-sidecar, pin-first and atomic-seal envelope can remain unchanged. The
current v17-specific prepublication app lookup cannot be reused as-is:
the authentic v15 fixture has no app to look up. A distinct, exact-pinned
v15 selector would need a branch-specific zero-app native read-back and a
strict verifier for the real v15 catalogue, the six plain role definitions,
empty accounts/bindings, exact historical ledger and complete v18 output.
Do not insert placeholder apps, allow other v15 pins, consult host policy
or characterize this as arbitrary or production migration support.
