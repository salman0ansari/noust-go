# Scoped team membership rehearsal

`noust-team-role-fixture` is a **disposable Linux role-admission
workflow**, not a login, permission endpoint, account service or
production role editor. It complements Go's existing access evaluator:
it checks and commits one membership change against the exact target team,
then can read the resulting permissions back independently.

The numeric principals, teams and application placements are fixed
synthetic inputs, not proof of anybody's identity. The fixture has no
usernames, passwords, tokens, service, directory lookup, or network.
Regular team owners can act only in the team they actually govern.
The built-in synthetic instance administrator can act across teams.
An environment-only operator does not acquire team management. Team
membership changes neither grant nor revoke instance machine/fleet rights.

## Rehearse a narrowly scoped promotion

Use an ordinary account, a private 0700 parent under `/tmp`, and a fresh
`noust-team-role-fixture-NAME` directory. Typical fixture actors:
account 1 owns team 1, account 2 is a viewer in team 1, account 3 owns
team 2, account 4 is the instance admin, and account 8 can operate
one environment but does not manage its team.

```sh
parent=$(mktemp -d /tmp/noust-role-demo.XXXXXXXX)
root="$parent/noust-team-role-fixture-demo"
noust-team-role-fixture init --root "$root"
# Preserve the returned current revision_sha256 as REV.
noust-team-role-fixture inspect --root "$root" --expect "$REV" --account 2 --team 1
```

A request uses these exact keys in the illustrated order. JSON whitespace
outside values is fine:

```json
{"actor_id":1,"team_id":1,"account_id":2,"operation":"set","role":"operator"}
```

```sh
noust-team-role-fixture plan --root "$root" --expect "$REV" --input - < membership.json
# Review the decision, REVIEW (review_sha256), and expected_next_revision.
noust-team-role-fixture apply --root "$root" --expect "$REV" --review "$REVIEW" \
  --input - --fixture-change < membership.json
noust-team-role-fixture inspect --root "$root" --expect "$NEXT_REV" --account 2 --team 1
```

`upsert` adds or changes an eligible account's team role; `set` requires
an existing membership. `remove` requires an empty role and clears the
same team's active preference only if that team was selected. Role names
are normalized only to the four built-in names; the review binds that
normalized semantic request. A denied change does not describe another
team's roster. Inactive/instance-only accounts are not given memberships.
A disabled owner row does not let the last **usable** team owner leave or
be demoted. An identical role assignment makes no writes.

## Revision and failure boundary

Keep the current revision independently. Plan reads only that exact
current generation; apply reevaluates the reviewed operation under the
same exclusive lease as its fresh commit. A concurrent winner invalidates
the other review. The document predicts the exact next revision, not
the success of a commit. If a successful response is lost, inspect with
the independently saved predicted pin. If that fails, inspect with the
previous pin solely to check whether its exact state survived. Do not
guess a revision or replay an approval. If neither pin works, the
fixture is quarantined, not resumed. An unpublished/uncertain write
marker prevents using the old grant even if its bytes survived.

The roster and its genesis/lineage are private fixture data, not
identities or credentials. The store has 48 meaningful changes of
history, no background jobs and no actual permission consumers. It
refuses instead of compacting older history; a no-op at capacity is
still harmless. It assumes a local private filesystem that honors
locks/rename/fsync and a trusted independently saved pin. This is not
tamper-proof against a same-UID adversary or rollback of both the image
and trusted revision. Use it only with these synthetic accounts.
