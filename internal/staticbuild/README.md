# Native local static build plan

This package ports a bounded **build-only** projection of the pinned
Python Noust 4.3.0 source at
`7dc982b8e1c8e5a472e2a0d538187e491637cc4e`. It resolves normalized
config and source, validates the static deployer's supported keys and
runtimes, selects a verified publish directory from local sample
descriptors, and can materialize and verify a fresh private artifact
without running a build. See
[noust-static-prepare](../../cmd/noust-static-prepare/README.md).

## Reference regeneration

Export exact pinned source blobs into a private directory, then use the
already-installed PyYAML module (never imported by the Go command):

```sh
pin=7dc982b8e1c8e5a472e2a0d538187e491637cc4e
for f in deployers/helpers/build_config deployers/helpers/project_file core/versions deployers/static; do
  git -C "$PINNED_REPO" show "$pin:src/noust/$f.py" > "$PRIVATE_DIR/${f##*/}.py" || exit 1
done
python3 -IB internal/staticbuild/testdata/oracle.py "$PRIVATE_DIR" |
  cmp - internal/staticbuild/testdata/cases.json
go test -race ./internal/staticbuild ./cmd/noust-static-prepare
```

The oracle validates the four file digests, invokes the named Python
configuration, argv, precedence, static eligibility and local publish
methods, and creates no real app/account or runtime. The Go fixture
narrows the accepted documents and applies independent artifact
validation beyond Python's index existence. Planned install/build
requests are never run. This is tested parity on the included subset,
not a registry, executor, runtime manager or general deployer.

## Reuse reference

The separate synthetic reuse projection invokes the pinned Python
`skip_build_cache` and `_install_release_dependencies` through the actual
lockfile/stamp decision with a recording fake runner and temporary files.
No version executable, `cp`, installation or real build is run or cached.
The fixed set covers 86 cases, including all nine lockfiles, exact
install argv quoting, package-manager precedence and fallback, modern
and legacy stamps, base scoping, no-cache, target occupancy, and all-or-
none Go results when a later dependency cannot be reused.

```sh
pin=7dc982b8e1c8e5a472e2a0d538187e491637cc4e
for f in deployers/helpers/release_build deployers/helpers/tree_names deployers/helpers/package_manager deployers/base/build deployers/base/release core/legacy_names; do
  git -C "$PINNED_REPO" show "$pin:src/noust/$f.py" > "$PRIVATE_DIR/${f##*/}.py" || exit 1
done
python3 -IB internal/staticbuild/testdata/reuse_oracle.py "$PRIVATE_DIR" |
  cmp - internal/staticbuild/testdata/reuse_cases.json
go test -race ./internal/staticbuild ./internal/release ./cmd/noust-static-prepare
```

The oracle asserts all six source digests. The 83 common cases describe
the same reuse/no-reuse result and dependency order. Three cases explicitly
record stricter rejection in this private Go lane: drift of
`npm-shrinkwrap.json` alongside an otherwise matching real lockfile, an
ambiguous duplicate JSON stamp key, and a directory masquerading as one
of the named lockfiles. `npm-shrinkwrap.json` alone does not qualify. The
bounded detached projection additionally refuses unsupported file types,
unsafe ownership, hardlinks, oversize metadata and unknown fact keys. A
pre-existing candidate dependency location is never followed. The only
observations read from eligible old dependency directories are the stamp
names; output does not contain raw versions, paths (other than documented
relative project labels), commands, lock data or dependencies themselves.
