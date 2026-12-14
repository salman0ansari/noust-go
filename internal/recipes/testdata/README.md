# Shipped recipe catalogue: offline reference

This is an allowlisted projection, **not an installer**. Source: Noust 4.3.0,
commit `7dc982b8e1c8e5a472e2a0d538187e491637cc4e`, directory `src/noust/recipes`
(tree `3145d957f6c8dc604c259125561463a9b55625b6`). Based on Noust,
Copyright (c) 2024–2026 Yago López Prado, AGPL-3.0-or-later; see the repository
LICENSE and NOTICE. The shipped projects are not bundled by this projection.

From a checkout with the original Python sources and PyYAML available, on Linux:

```sh
python3 -IB internal/recipes/testdata/generate.py src
```

The default verifies all three generated files byte for byte. Append `--write`
to regenerate those files. This is test tooling only: no Python, YAML reads,
Git, external services or runtime refresh are needed for a Go lookup.

## Provenance and limits

* Read only the 440 top-level `*.yaml` files and `tested.json` for data. The
  three reference files are `catalog.py`, `model.py` and `tested.py`. Before
  parsing, check the SHA-256 of the concatenation of
  `<lowercase SHA-256 hex><two spaces><basename><LF>` for these 444 files
  in ascending ASCII filename order, against a constant in `generate.py`.
  Each input must be a regular non-symlink file of at most 64 KiB. Nested
  assets, user recipes, operator overrides and catalogue packages are not read.
* The generator uses PyYAML's safe loader on those pinned documents and copies
  only public fields from schema 2. It does not validate complete recipe
  semantics, resolve assets, render templates or execute recipes. Upstream
  `schema.py` defaults an absent `available` to true and `kind` to native;
  `Recipe.summary()` maps an empty version to null. One listed-only card
  (Whoogle) has a version. Descriptions are upstream prose, not instructions
  or evidence of compatibility. No environment values or deploy payloads ship
  in this index. Missing caution labels are not a safety assessment.
* The 430 `available` entries reflect only the pinned catalogue. Ten are
  listed but unavailable. Nine have a published `root_equivalent` warning
  label. A `tested` object records a past upstream harness result, not a run
  here. Its `current` compares that result's version with the **pinned**
  recipe version, not a registry. All 430 historical records happen to match
  this snapshot. A missing record means no evidence here, not a failed test.
* The test oracle extracts only the reviewed `list_recipes`, `search_recipes`
  and `tested_view` function definitions from the pinned Python files and
  reads the closed lists in `model.py`. In-memory cards and historical
  records replace file discovery; the catalogue package is never imported.
  Error construction is stubbed to check invalid enum rejection, not runtime
  CLI wording. It does not compare full recipe summaries or API responses.

## Expected results

`data/catalog.json` contains one JSON object per card, ordered available first,
then by lowercased title (no tied titles here). `search.json` contains 1,284
valid filters and their ordered name arrays, including every name as a query,
all 777 distinct tags, 18 categories, two kinds, nine reason codes, tested and
untested, empty matches, cross-field conjunctions and Unicode cases.
`--reason` implies unavailable. Query words must all occur in the joined
name, title, slogan, description, category and tags; tag matching is exact
after lowercasing. The three invalid enum checks are separate from these
vectors. `data/manifest.json` records provenance, counts and output digests.
