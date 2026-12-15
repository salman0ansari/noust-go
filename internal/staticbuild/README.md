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
