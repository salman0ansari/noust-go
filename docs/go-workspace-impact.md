# Preview workspace impact offline

Which apps are affected by a change to a shared package? On Linux,
build the [Go CLI](GO.md#build-and-verify) and point it at a trusted,
stable local checkout. Reading pinned descriptors requires normal Linux
procfs. Supply the changed paths yourself:

```sh
"$bin" workspace impact "$PWD" --changed packages/ui/src/button.ts --changed apps/docs/index.ts --json
```

This is a read-only preview for a **supported pnpm or pnpm/Turborepo
workspace**. It reads local descriptors as data. It does not inspect Git,
discover a change list, read changed files, run Node or package scripts,
check a registry, open the Noust database, or generate deployment commands.

## Inputs

- `ROOT` must be an absolute, clean path to a local directory other than
  `/`. Symlinks in the root path, relevant workspace traversal or selected
  descriptors are refused, as are hardlinked descriptors and device changes
  below the root. Use a checkout that is not being modified while you run
  the command. This is not a historical snapshot.
- Pass `--changed REL` once per path and `--json` exactly once. Specify
  **1 to 100 distinct** repository-relative names, each no more than
  240 bytes. Names are case-sensitive and use `/` separators. Accepted
  characters are ASCII letters, digits, periods, hyphens, underscores and
  `@`. Empty components, `.`, `..`, `.git`, `.hg`, `.svn`, glob patterns,
  absolute names and flag-like arguments are not accepted.
  Names need not exist: renamed or deleted files can be represented.
- A root `package.json` and `pnpm-workspace.yaml` must exist. The root
  also needs a pnpm manager declaration or a `pnpm-lock.yaml` file.
  The YAML may contain only a `packages` list, with literal relative
  workspace directories and simple `prefix/*` patterns. Ordered, quoted
  exclusions such as `"!apps/hidden"` are supported. More general globs
  and recursive discovery are not supported.
- At most 100 patterns, 100 packages, four directory levels and 4,096
  listed directory entries are supported. Directories without a
  `package.json` do not count as packages; an empty workspace is refused.
  A manifest or workspace YAML file may be at most 256 KiB, with a
  combined read limit of 4 MiB. Contradictory package-manager or workspace
  markers are refused. `turbo.json`, `pnpm-lock.yaml` and `.npmrc` are
  regular-file presence markers; their contents are not read.

## Read the report

The JSON identifies its `scope` as `workspace_impact_preview`, sets
`offline: true` and lists the detected `tool` and `package_manager`.
Each `workspaces` row contains the package `name` and relative
`directory`, an `app_type` (`nodejs`, `nextjs` or `null`),
a classification `reason`, and the following:

- `deployable`: classified as an application in this narrow profile.
  **Not** a readiness, permissions, dependency installation or safety check.
  The report also includes libraries, which cannot be marked affected.
- `depends_on`: sorted direct in-workspace links by declared package name.
  Resolution of aliases and link targets, external dependencies, versions
  and lockfile contents are not considered. Cycles do not repeatedly add entries.
- `watch_paths`: for each app, its directory and transitive workspace
  dependencies (as `DIR/**`), followed by recognized root files that
  actually exist. A change below a watched directory matches; the bare
  directory and similarly named siblings do not. Recognized root file
  changes affect all apps. A marker already missing from the checkout
  cannot establish an earlier watch. An app may have up to 100 watches.
- `matched_paths`: supplied paths that match these watches, in the same
  order you supplied them. `affected` is true precisely when this array
  is nonempty.

Unmatched paths are not errors. For example, a docs-only change outside
any watched directory does not mark an app affected. For a large rename,
supply both old and new paths. A library's own files can affect a watched
app even though the library's row always has `affected: false`.

## Limits and verification

The reference behavior comes from the pinned Noust 4.3.0 Python detector
at `7dc982b8`, especially its dependency closure and watch patterns.
This Go command is a narrower operation. Python can fetch source and
supports other workspace formats and frameworks. The Go CLI neither
calls the Python detector at runtime nor ports the Python `workspace
detect`/`create` commands, its build steps, HTTP routes, or webhooks.
It does not interpret Turbo tasks, arbitrary workspace globs, or repository
hooks. It does not look inside arbitrary nested source directories to
identify another framework. Unsupported or ambiguous descriptor sets
produce no report rather than a partial result.

Exit 0 is a complete report (possibly with no affected apps) or help.
Exit 2 means invalid arguments. Exit 1 means the preview could not be
made or written. Errors do not include supplied paths or manifest data.
Discard any partial output after a write failure.

See the [reference fixtures](../internal/workspace/testdata/) for the
pinned comparison and its boundaries. No test deploys an application.
