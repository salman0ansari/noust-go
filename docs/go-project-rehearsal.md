# Create and undo a project without a server

Use `snapshot demo` to try the native owner workflow on Linux. The binary
creates two fictional teams in a **new** private directory. It does not
need Python, an import, an account, a running Noust service or a network.
The demo has no apps, memberships, permissions, secrets or deployments.
`production` is the default **environment label**, not a production target.

This guide uses the default organization-only profile. For a fresh,
separate inventory that also supports inert app records, see the
[static registration demo](go-static-app-demo.md).

## Try it

[Build the Go binary](GO.md#build-and-verify) first and keep `$bin` set.
Use an ordinary user on a private local filesystem. Run these commands in
one shell. They create disposable data with `mktemp`; only the two list
commands use `NOUST_DATA_DIR`. The other commands take an explicit root.

```sh
(
  set -eu
  umask 077
  lab=$(mktemp -d)
  root="$lab/books-demo"
  db="$root/state/noust.db"
  pin() { sha256sum "$db" | cut -d' ' -f1; }

  "$bin" snapshot demo --root "$root"
  seed=$(pin)
  cp "$db" "$lab/seed.db"

  "$bin" snapshot edit --root "$root" --expect "$seed" -- \
    project create Books --team east --slug books
  project=$(pin)
  "$bin" snapshot edit --root "$root" --expect "$project" -- \
    environment create Staging --team east --project books --slug staging
  stage=$(pin)
  "$bin" snapshot edit --root "$root" --expect "$stage" -- \
    environment rename staging QA --team east --project books
  qa=$(pin)
  "$bin" snapshot edit --root "$root" --expect "$qa" -- \
    project rename books 'Books India' --team east
  reviewed=$(pin)

  NOUST_DATA_DIR="$root" "$bin" project list --team east --json
  NOUST_DATA_DIR="$root" "$bin" environment list --team east --project books --json
  "$bin" snapshot status --root "$root"

  "$bin" snapshot rollback --root "$root" --expect "$reviewed" --to "$seed"
  cmp "$lab/seed.db" "$db"
  printf 'Restored the original database byte for byte.\n'
)
```

The first edit creates project `east/books` and its `production` label in
**one transaction**. If either insert fails, neither takes effect. The
second creates `staging`, and the next two change only the display names.
The JSON lists should show `Books India`, `Production` and `QA`; the slugs
stay `books`, `production` and `staging`. The `default` team's inventory is
unchanged. Other optional resource counts are `null` when the demo has no
corresponding table. A successful `cmp` prints nothing.

In the example, each pin is read immediately after its own successful
command in a new, single-operator workspace. For subsequent work, review
`snapshot status`, confirm `demo: true` and supply the **reviewed**
`sha256` to `--expect`. Do not automatically retry a conflict against the
latest bytes. A rollback restores a whole file, not a single field; earlier
and later generations remain valid rollback targets. No command copies
the state into an installation.

To measure what is missing before and after each edit, [compare the same
project manifest](go-manifest-demo.md) against the selected generation.

## Rules

* Only `snapshot demo --root NEW` starts a demo. The parent must be owned
  and private (0700), and the root must be a new absolute path. An ordinary
  [imported copy](../internal/edit/README.md) cannot create projects or
  environments. Imported tag and rename behavior is unchanged.
* After the literal `--`, use `project create NAME --team TEAM --slug SLUG`
  or `environment create NAME --team TEAM --project PROJECT --slug SLUG`.
  Both renames also require complete parent selectors. No guessed team,
  generated slug, team change, tag edit, delete, move or implicit grant is
  supported. Creation requires a unique slug **under that owner**. Names
  are trimmed, 1–80 graphic Unicode characters, with no leading dash.
  Slugs are lowercased ASCII letters, numbers and interior hyphens (1–40).
  Malformed input exits 2. Unknown owners, duplicates, unchanged names,
  stale pins, invalid files and contention exit 1.
* The seed uses the pinned [owner schema and fixtures](../internal/projectshape/)
  plus a **minimal** v18 read model with empty resource tables. It is not
  a complete server schema. Use only the documented CLI flow. Do not
  insert your own data, open a server on it, or move or edit its files.
* Before a change, the editor checks the owner, private modes, directory
  identities, content pins, complete SQLite catalog and owner hierarchy.
  Every retained revision must descend from this root's reproducible
  seed by exactly one allowed operation. Branches after rollback are
  permitted. The seed is bound to the pinned SQLite implementation and
  schema: use the same build throughout. If verification fails, start
  a fresh demo. These checks assume a trusted operating-system account,
  not protection from a hostile process running as that user.
* At most 16 distinct generations, including the seed. Each is stored as
  a complete owner-read-only file. The directory lock is nonblocking;
  backups are synchronized before atomic selection. A crash or output
  failure can leave the selection uncertain. Check status; do not repair
  markers, auto-retry or treat these files as signed backups.

## Recheck the behavior

```sh
go test -race -count=1 -run 'Test(Demo|ProjectDemo|TeamStoreReference|ParseExplicitSelectors|ParseNeverDefaultsOrGuesses)' \
  ./cmd/noust-go ./internal/edit ./internal/projectshape
```

The tests compare a pinned Python 4.3.0 `TeamStore` fixture against 16
synthetic cases, including a failed second insert followed by retry, plus
owner ordering. They also check concurrent writers, retained branches,
public CLI readback, no new permissions, and exact whole-file recovery.
This adds no HTTP route, host action, live authorization or Python import.
