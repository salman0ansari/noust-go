# Edit a disposable snapshot

A local rehearsal, not a production migration. The viewer stays read-only.
This Linux CLI can change application tags and organization display names on
a **new, private copy**. It has no implicit data path, external credential,
network, audit-log or host integration. It never replaces the import file.
Do not run it as root, next to a running service, on a shared filesystem or
against a live server. Never load the edited result back into production.

This page covers **imports**. [Check the fresh schema](../../docs/go-fresh-schema.md)
without opening a database file. For a separate workflow that needs no input
database, use the [synthetic owner demo](../../docs/go-project-rehearsal.md).
Only a fresh demo can retain created projects or environments on disk.
A demo does not accept team changes, application tags or implicit owner
flags. To try a static registration against a full fresh database without
saving anything, use [snapshot trial](../../docs/go-owner-trial.md).

## Rehearse and undo

Use the [synthetic inventory setup](../../docs/GO.md#explore-a-disposable-copy).
Once the seeder has exited, leave the viewer stopped. Keep the same shell
with `$bin`, `$work` and `$NOUST_DATA_DIR` set. The input must be named
`snapshot.db`, not the name used by a running installation.

```sh
umask 077
lab=$(mktemp -d)
root="$lab/workspace"
cp "$NOUST_DATA_DIR/state/noust.db" "$lab/snapshot.db"
original=$(sha256sum "$lab/snapshot.db" | cut -d' ' -f1)

"$bin" snapshot init --root "$root" --from "$lab/snapshot.db" --sha256 "$original"
"$bin" snapshot edit --root "$root" --expect "$original" -- \
  app tag add site01.example.test demo
NOUST_DATA_DIR="$root" "$bin" list --tag demo --json

"$bin" snapshot status --root "$root"
now=$(sha256sum "$root/state/noust.db" | cut -d' ' -f1)
"$bin" snapshot rollback --root "$root" --expect "$now" --to "$original"
cmp "$lab/snapshot.db" "$root/state/noust.db"
```

`--expect` must match the current file's lowercase SHA-256, not a revision
counter. Review the current state before picking it. The command reports
`sha256`, `original_sha256`, and all verified `backups` (including the current
file), sorted by digest rather than time. An edit or rollback includes
`previous_sha256`. A rollback restores the selected **whole file** from this
workspace only, including other edits at that point. The prior selection
remains available. A missing, already-current or stale target is refused.
A digest checks content, not who produced the file.

## Supported changes

Pass one of these after the literal `--` on each `snapshot edit` command.

| Change | Meaning |
| --- | --- |
| `app tag add DOMAIN TAG...` | Merge one or more tags, keeping existing members. |
| `app tag remove DOMAIN TAG...` | Ignore missing tags. |
| `app tag set DOMAIN [TAG...]` | Replace all tags. Omitting tags clears the set. |
| `team rename TEAM NAME` | Change a team's display name. |
| `project rename PROJECT NAME [--team TEAM]` | Select a project by its owner and slug. |
| `environment rename ENV NAME [--team TEAM] [--project PROJECT]` | Select an environment by owner, project and slug. |

The implicit team and project are both `default`. Quote names with spaces.
Selectors are ASCII and domain arguments are bare. Tags use the original
[AppTags](../../src/noust/core/app_tags.py) normalization, including
case-folding, de-duplication, a 16-tag maximum and a single UTC timestamp
for each replaced set. Display names are trimmed, 1–80 graphic Unicode
characters. Unlike the Python fallback, a blank name is refused, as are
control characters and leading dashes. The response omits creator identities.
Names do not change slugs, resource ownership, membership or permissions.
No CLI action is forwarded to a server. There is no production audit entry.

## Safety and recovery

* Use a trusted, closed, standalone v18 input file, 0400 or 0600, owned by
  your ordinary account, at most 32 MiB. The input's parent and the new
  workspace's parent must be 0700. No symlinks, hardlinked input, SQLite
  sidecars, untrusted writers, nested workspaces or pre-existing target.
  The caller must verify provenance. The program cannot prove an arbitrary
  file is a backup merely by inspecting its filename.
* Each command obtains a nonblocking advisory lock. The workspace binds its
  marker to the owner/device/directory identities. Backups are distinct
  0400 files, bound to the workspace and their own file identities. Each
  command checks the bytes of all generations and the active selection.
  Never modify, copy or rename individual workspace files. All generations
  contain the complete database and must be treated as sensitive, including
  fields the viewer and this CLI never show.
* Edits use a private candidate and a single SQLite transaction. Schema v18,
  quick-check, ordinary writable tables, no metadata triggers or generated
  columns, restricted SQL operations, private modes and digest checks gate
  publication. An imported copy can only replace tag rows or update a name.
  There is no install, migration, service probe or command execution.
* The new backup is synchronized before atomic replacement of the working
  file. Validation, lock, transaction or precondition failure leaves the
  selected bytes unchanged. This is not a crash-proof transaction across
  multiple files. If interrupted, check `snapshot status`; if that fails,
  begin again with a new root and the known-good original copy. Do not edit
  markers or manually repair partial files. An output or sync failure after
  the switch can require checking which version was selected.
* The limit is 16 distinct generations and 128 MiB of retained backups.
  The working file and transient copies take additional space. There is no
  pruning. Rollback to an existing backup works even at the limit.
* Standard output is JSON on success, except for help. Exit 1 means a
  refused or failed operation. Exit 2 means a malformed option or change.
  No production login, token, environment or external service is required.

Run `go test -race -count=1 ./internal/edit` as an ordinary Linux user. All
fixtures are disposable. Tests include failed mid-set constraints, digest
conflicts, wrong schema, locks, backup substitution, permissions and exact
byte restoration.
