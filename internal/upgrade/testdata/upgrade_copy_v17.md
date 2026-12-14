# Synthetic fixture for offline v17 → v18 copy

This one reviewed fixture contains no account, secret, host configuration,
credential, job payload, or real deployment. The app is the static
`migrating.example.test`, with fixed owner names `sample/migration/staging`,
a primary and one alias, the tag `violet`, and one inert approval row.
The app path `/fixture/prebuilt` is a stored label, not a path the test opens.

`upgrade_copy_v17.db.gz` is the canonical, gzip-compressed fixture generated
with CPython 3.12.16 and SQLite 3.53.1. It decompresses to 1,490,944 bytes,
SHA-256 `488c2a0f93985cb95d4456957aa695b487d0939cc00fba4c6fd61e39cc28c6e0`.
Its SQLite header describes rollback journal mode and it needs no sidecar.

Start with `v16.sql` at SHA-256
`3b5fd67c4f7753e02d4c2bfa2049aacab32bf07da3e9a932f826dd28054d40da`.
The developer oracle supplies only the fixture rows in the expected JSON.
It uses the real `NoustStore._migrate_v16_to_v17` and original DDL
transaction on `:memory:` from upstream
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e` (Noust 4.3.0).
The two existing timestamp fields are fixed. The isolated reference
process checks the full upstream Python source-set digest used by the
[v15 fixture](trial_v15.md), and refuses writes, other databases,
network and subprocesses. It does not construct a host Noust store.
It serializes v17, opens the bytes in a separate memory connection and
runs the pinned upstream `NoustStore._run_migrations(17)`.

`upgrade_copy_v17.expected.json` contains the v17 and v18 catalogue
counts and a digest over each sorted SQLite schema field followed by a
zero byte (`type,name,tbl_name,sql` for non-null SQL). It also records
the owner join, domains, tag, approval and schema ledger inspected
in Python, including six new nullable approval columns. The Go process
test verifies all of those facts and its own output digest. It does not
compare physical v18 database bytes across SQLite versions, or use
Python at test/runtime.

To exercise the real Go command, set `NOUST_TEST_UPGRADE_COPY_CLI` to the
absolute independently compiled native binary, and
`NOUST_TEST_UPGRADE_COPY_CLI_SHA256` to its expected hash. Run as a
non-root Linux user with the project's pinned Go/CGO tooling:

```sh
go test -mod=readonly -race -count=1 -v \
  -run '^TestNativeUpgradeCopyProcess$' ./cmd/noust-go
```

This starts an actual native process for each action with blank PATH and
a disposable HOME. It verifies immutable source bytes/inode, wrong-pin
and wrong-version refusal, no overwrite, sealed output and no sidecars,
then checks real `list` and `status` reads against the new copy.
This is not an arbitrary-snapshot migration, in-place upgrade, or an
installation/host compatibility test.
