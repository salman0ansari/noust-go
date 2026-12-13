# Preview a Noust manifest in Go

[internal/manifest](../internal/manifest) accepts the **JSON** representation of
a Noust version 1 manifest. It checks the document and computes a proposed
change list from caller-supplied data. It has no executor, secret resolver,
filesystem access or network client. A successful preview says nothing about
whether a deployment would work.

For example, this manifest requests one application and a backup schedule:

```json
{
  "version": 1,
  "applications": [{
    "domain": "shop.example.test",
    "source": "https://example.test/shop.git",
    "env": {"API_KEY": {"from_env": "SHOP_KEY"}},
    "backups": {"schedule": "daily"}
  }]
}
```

With an explicitly empty standalone server, the result is one `app.create`
and one `app.backups`. The create action is **unverified**: the planner never
looks up `SHOP_KEY`. See `TestShopPreview` in
[plan_test.go](../internal/manifest/plan_test.go).

## Try it offline

Save the example as `sample.json`, then run the native executable:

```sh
noust-go manifest validate - --json < sample.json
noust-go manifest plan - --empty --json < sample.json
```

The dash is required. Only stdin is read. The CLI deliberately has no
file resolver, remote context, YAML parser, export or apply path.
Validation returns counts, not the Python CLI's names. An empty-inventory
plan reports a digest, counts by action kind, and how many decisions need
verification; no targets, identifiers, raw warnings, credentials or
commands are printed. Check `complete` before interpreting zero changes.
It refers **only** to the hypothetical empty inventory, never a running
installation. With `--check`, planned changes return exit 2, an incomplete
zero-change preview returns 1, and a complete no-change preview returns 0.
Other failed validations exit 1. Invalid CLI arguments exit 2 with no
report. A digest is not authorization for a subsequent operation.

## Library contract

1. Limit input at the reader (`io.LimitReader(r, manifest.MaxBytes+1)` with
   `io.ReadAll`; check the read error). Pass the bytes to `manifest.ParseJSON`.
   Do not drop the extra byte: an oversized document must fail, not be truncated.
2. For validation, return `doc.Summary()` to the caller. It contains counts only.
   On failure, use the error's normal string or JSON form, not the raw
   `FieldError.Field` (which may identify an unknown key or a variable).
3. For comparison, call `doc.Preview(inventory)`. Inspect warnings even when
   `plan.Empty` is true; this means **zero planned actions**, not complete
   coverage. Never treat `manifest.EmptyInventory()` as a fallback for
   inaccessible state. It is an explicit hypothetical baseline, with no fleet.

The parser accepts exactly one UTF-8 JSON document up to 1 MiB, with an
integer `version` of 1. The optional sections are `name`, `projects`,
`applications`, `cron`, `servers` and `placements`. Each of the last four
lists is limited to 200 entries. An app may have up to 200 variables. Server
and placement label maps allow 16 keys each. Projects and nested arrays such
as aliases and databases are bounded by the document size. The decoder rejects
duplicate members, unknown fields, invalid Unicode, nesting beyond 16 levels,
and ambiguous sources or variable references. It does not interpret YAML,
evaluate commands or ask systemd to validate calendar expressions.

## Supplying inventory

Use an authorized, complete point-in-time view for each compared server.
[Inventory](../internal/manifest/inventory.go) is an in-memory comparison
model, not a schema for directly decoding API responses.

- Always provide `Local` with non-nil `Teams`, `Projects` and `Applications`.
  Key these by team slug, `team/project` and primary domain, respectively.
  Project values list existing environments. Supply normalized inventory
  including all aliases, databases, limits, health and backup settings.
  An absent list of aliases or databases means **none**, not unknown.
- An allocated empty inventory map means known empty. A nil `Jobs`, `Nodes`
  or `Placements` map causes a warning and skips the affected comparisons
  when requested. Job comparisons use `CommandFingerprint` on both sides,
  plus schedule and configuration; no command is printed or launched.
- Key `Remotes` by case-sensitive server name. Missing remote groups produce
  warnings, never requests to the named host. Groups comparing applications
  require the same complete core maps as the local group.
- In desired placements, absent servers or labels leave that selector out of
  the comparison. An explicit empty list or map compares against empty state.
  Planned actions retain document order within each action kind. Unmanaged
  resources are listed separately, never scheduled for deletion.

## Limits of the comparison

The reference is the [Python manifest implementation at 7dc982b8](https://github.com/salman0ansari/noust-go/tree/7dc982b8e1c8e5a472e2a0d538187e491637cc4e/src/noust/manifest)
with `compare_env=False`. The [golden cases](../internal/manifest/testdata/plans.json)
compare complete reports against that implementation using synthetic inventory,
an in-memory transport and a refusing resolver. Run `go test ./internal/manifest`
to check them without Python or a server.

The Go parser is deliberately stricter about duplicate JSON members, scalar
types, malformed strings and control characters in metadata. It does not
reproduce Python coercion of arbitrary false-like values or all calendar
normalization. Credentialed URLs, query strings, fragments, local paths and
non-HTTPS sources are hidden in source summaries; that can change a digest.
Variable values and reference targets are discarded. Existing applications
with declared variables are marked for an unverified update, not claimed
to have matching or differing values.

Treat full plans as private: they can still contain domain names, ordinary
HTTPS repository paths, variable names, branches, labels and other operator
metadata. Return counts rather than raw plans across trust boundaries.
A digest hashes the ordered displayed action tuples (kind, target, summary,
elevated), not the original input, credentials or approval to apply.
