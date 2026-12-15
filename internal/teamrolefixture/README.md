# Scoped team membership admission reference

Pinned Noust Python source:
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`.
The reference exercises actual pinned `TeamStore.add_member`,
`member`, `remove_member`, last-owner check, team scope, exact placement
permissions and team role validation with inert, in-memory rows. It
uses actors already identified by fixture ID; no real application
routes, login, token, elevated credential or directory is invoked.

```sh
pin=7dc982b8e1c8e5a472e2a0d538187e491637cc4e
for f in core/permission_catalog core/access/builtin core/teams/model core/teams/scope core/teams/repository core/accounts/role_rules web/permissions/team_roles web/permissions/principal; do
  git -C "$PINNED_REPO" show "$pin:src/noust/$f.py" > "$PRIVATE_DIR/${f##*/}.py" || exit 1
done
python3 -IB internal/teamrolefixture/testdata/oracle.py "$PRIVATE_DIR" |
  cmp - internal/teamrolefixture/testdata/cases.json
go test -race ./internal/accessgo ./internal/teamrolefixture ./cmd/noust-team-role-fixture
```

The oracle hashes the eight source blobs and compiles only the referenced
Python definitions. It reproduces 42 operations across 12 traces of
scoped admission and resulting permissions. 39 decisions match; three
rows deliberately deny earlier: an inactive target cannot newly gain
membership, and a disabled alternate owner cannot justify demoting or
removing the last usable owner. The decision reuses Go's existing
`accessgo.Compile` at the exact team, not the union of permissions across
teams, and out-of-plan operations are not storage writes. Field presence,
lookup and normalized identity are validated before the fresh application.

The independent revision fences, finite history, preflight hash for
read-only lost-response inspection, and exclusive local transaction are
new fixture protections; the oracle does not claim Python uses those file
or transaction formats. A future change to the seed topology, effective
roles, normalized API or ledger semantics must use an explicitly revised
fixture schema. It cannot upgrade production tenant permissions or
serve as an authenticated principal.

See the [CLI workflow](../../cmd/noust-team-role-fixture/README.md).
