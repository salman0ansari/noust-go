# Protected policy-only foundation

This internal-only fixture can hold or lift a single synthetic
`.test` app's policy. It has no worker or command-line entry point, deploy
or rollback operation, stage or approval, real inventory, timers, roles,
or audit log. It does not affect the currently served release. It does
not provide admission or activation enforcement.

A new fixture is a fresh explicit NJQ3/NRP3 `policy-only` pair with both
legacy-reserved marker filenames but incompatible marker contents and
seals. It cannot adopt legacy, M1 identity-only or any future executable
profile. The ledger owns one typed policy row and two identity rows.
The empty workspace is kept locked and paired by owner, domain,
generation and inode while the ledger transaction is in force.

The initial revision is 1 (open). A hold requires a matching expected
revision and reason `incident` or `maintenance`, and stays in force
until an explicit matching lift (which takes no reason). No timestamps
are accepted. Open revisions are odd and held revisions are even, so
the final possible held revision always has one lift left. A stale
revision is refused, even if the desired state happens to match.
Matching already-current requests are observations, not writes.
Changing an existing hold's reason requires lifting it first.

Status, invalid inputs, stale revisions and no-ops do not open a
writable database. A real transition commits one conditional SQLite
update under both fixture leases; if commit is uncertain, observe
the actual policy separately, never retry blindly. Hot journals,
unexpected entries, legacy profiles and unrelated peers are refused.
These are trusted owner-private synthetic fixtures, not protection from
a filesystem owner manually modifying the same files.
