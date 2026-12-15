# Search the shipped recipe catalogue

Use the [Go binary](GO.md#build-and-verify) on its own. No data directory,
Python installation, Docker daemon or server is needed for this command.

```sh
"$bin" recipe list --origin shipped -q "password manager" --category security
"$bin" recipe list --origin shipped --tag uptime --kind native --tested --json
"$bin" recipe list --origin shipped --reason archived
```

For example, the last command lists **MinIO** and **Whoogle Search**. Both
are marked unavailable. Whoogle still has a version in the catalogue:
a version alone does not mean an app is available.

This command searches the **440 public recipe cards** shipped in Noust
4.3.0 at `7dc982b8`. It does not read a machine's catalogue. It ignores
imported packages and operator overrides, including overrides which could
replace a shipped entry in Python. The explicit `--origin shipped` is
required. There is no install, update, download, registry lookup, host
probe, script execution or corresponding Go HTTP route.

## Narrow the results

Filters combine with **AND**. The 430 entries marked available in the
pinned release sort first, followed by the ten marked unavailable. Each
group sorts by title, ignoring case.

- `-q` or `--query`: every whitespace-separated word must occur somewhere
  in the name, title, slogan, description, category or tags. Words are
  case-insensitive substrings, not a phrase or a regular expression.
  Limit: 512 UTF-8 bytes and 32 words.
- `--tag`: one whole tag, case-insensitive, without trimming (128 UTF-8
  bytes maximum). An empty tag or a query with no words adds no filter.
- `--kind`: `native` or `compose`. This describes the recipe, not the host.
- `--category`: `ai`, `analytics`, `automation`, `backend`, `business`, `cms`,
  `communication`, `data`, `development`, `files`, `media`, `monitoring`,
  `productivity`, `search`, `security`, `smart-home`, `utilities` or `other`.
- `--unavailable`: show only entries marked unavailable in the catalogue.
  `--reason` implies this filter and takes one code: `licence`,
  `not_for_production`, `no_image`, `not_an_application`, `host_ports`,
  `archived`, `platform_stack`, `root_equivalent` or `no_sign_in`.
- `--tested` or `--untested`: select entries with or without a recorded
  past harness run. Missing evidence does not mean a test failed.

Use exact lowercase values for kind, category, reason and origin. Supply
each flag once. Both `--key value` and `--key=value` work. Use the latter
for search text beginning with a hyphen. Non-whitespace control characters
and invalid UTF-8 are rejected. Empty results are successful.

## Read the output

Plain text retains the catalogue's root-equivalent warnings. A warning
label such as `docker_socket` or `agent` is different from an unavailable
reason. No missing warning, test record or availability flag is an
assessment of whether the app is safe to run on your machine.

Use `--json` before `recipe` or after `list`. This is a **subset** of
Python's metadata, not the full summary or an installation document.
The envelope identifies `scope: shipped_metadata`, the full `source_commit`,
`availability: catalogue_only` and `tested: recorded_harness_run`. It
contains `total`, an ordered `items` array and an empty `problems` array
for this pinned set only. It cannot report problems in other catalogues.

Each item gives name, title, slogan, description, category, tags, kind,
version, origin, available, unavailable_code, root_equivalent and tested.
A missing version, reason, warning or run is `null`. A recorded run has
a version, date and `current` flag: **current means the versions match at
the pinned commit**, not that the software is up to date or tested here.
No variables, executable recipe bodies or setup commands are included.

Exit 0 means a complete result or help, 2 means invalid usage or filters,
and 1 means a catalogue, cancellation or output error. Discard partial
output on errors. See the [offline reference](../internal/recipes/testdata/README.md)
for projection provenance, limits and how to reproduce the Python search cases.
