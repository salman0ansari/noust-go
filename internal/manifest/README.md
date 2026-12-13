# Noust v1 manifest preview

`ParseYAML` and `ParseJSON` each validate one bounded document.
`Summary` gives counts, and
`Preview` computes proposed actions from an explicit offline inventory.
Neither deploys anything. See the [tested example and inventory contract](../../docs/go-manifest.md)
for input limits, unavailable-state behavior and differences from Python.

## Compare recorded static app identities

The [read-only CLI comparison](../../docs/go-manifest-static.md) uses
this narrow subset of **existing v1 syntax**:

```yaml
version: 1
applications:
  - domain: shop.example.test
    type: static
    team: east
    project: shop
    environment: production
```

After `ParseJSON` or `ParseYAML`, check `doc.StaticAppsOnly()` before selecting
inventory, then call `doc.PreviewStatic(in)`. The document needs exactly these
keys and 1–200 distinct apps. Type is literally `static`; domains under
`.test` and the three owner slugs allow ASCII case and outer spaces. No
defaults, project block, names, optional fields (even null), sources, recipes,
variables, TLS, aliases or runtime settings. Ordinary `Preview`, `--empty`
and the project-only demo comparison do not opt in to these checks.

Supply a single verified, authorized **static-only** demo generation as
`StaticInventory`. Verify primary domains, static metadata and unique owner
IDs/links before projecting to slugs. Do not hide non-static apps or merge
generations. Provide all three collections, including a non-nil empty app
slice if no apps exist. Each inventory category (teams, projects, total
environment labels and apps) is limited to 200 rows. Use canonical lower-case
keys; each project must have its recorded `production` label. Inconsistent
links, duplicate domains and incomplete inventories are errors, not drift.

`StaticPlan` JSON includes only `matched`, `missing`, `wrong_owner` and
`complete`. Complete means **every declared identity matches**, not that the
site is deployed, healthy or reachable. Undeclared apps are not changes.

- An absent app has no source or recipe, so [Python v1](../../src/noust/manifest/plan.py)
  warns rather than proposing `app.create`. Missing projects or environments
  can still cause separate suggestions. The upstream default for `ssl` is
  creation-only; this check never creates an app or consults TLS.
- A domain under another owner can produce `app.move` **without** a warning.
  This is drift, never an instruction to move a resource. Both cases are
  incomplete. The private `StaticPlan.Plan` preserves the ordinary dry run
  for internal comparisons. Never log it or infer a match from its digest,
  empty action list or warning count.

Run `go test -race ./internal/manifest` offline. The [paired fixtures](testdata/static_plans.json)
compare full reports and action digests for eight JSON/YAML cases. To reproduce
with Python 3.12 and PyYAML 6.0.4 in a checkout of the pinned Noust sources:

```sh
python -IB internal/manifest/testdata/static_oracle.py src | cmp - internal/manifest/testdata/static_plans.json
```

The [test-only oracle](testdata/static_oracle.py) checks pinned file hashes,
uses a refusing resolver and an in-memory transport limited to three reads.
It does not contact a server. No Python is required by the Go library.
