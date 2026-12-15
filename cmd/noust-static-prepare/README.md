# Native static build planning and artifact preparation

`noust-static-prepare` is a standalone Go command for a small, detached
static project on Linux. It resolves the effective build block, inspects
the actual base/publish tree, and prepares and verifies the **exact reviewed
public artifact**. It does not install dependencies, execute build/start
commands, open a network connection or start a service. It does not change
`noust-go`, the guarded deployment fixture, or a release selection.

## Try it with the included sample

Run as an ordinary account with the existing Go module cache:

```sh
base=$(mktemp -d /tmp/noust-static-demo.XXXXXX)
bin="$base/noust-static-prepare"
out="$base/noust-static-artifact-demo"
go build -o "$bin" ./cmd/noust-static-prepare
cp -R cmd/noust-static-prepare/testdata/repo "$base/source"
chmod 700 "$base/source"
"$bin" plan --root "$base/source"
# Inspect the JSON review, then copy its review_sha256 here:
review=REVIEW_SHA256
"$bin" prepare --root "$base/source" --expect "$review" --output "$out"
"$bin" verify --root "$out" --expect "$review"
```

The example selects `apps/web/dist` because the build block declares it,
although `apps/web/public` also contains an index. The prepared directory
contains `payload/` and a canonical `provenance.json`. The source tree
remains unchanged. The emitted tree/index fingerprints use the same
framing as the existing native private-release planner.

## What the plan means

- The applicable document is the repository's one `noust.yaml` or
  `.noust.yaml` unless `--operator -` supplies a replacement build document
  on stdin. Even an empty operator document wins the whole block, and
  the ignored repository document is not parsed. Repeat the exact
  operator input during preparation.
- The report binds the selected input document hash, normalized build
  options (including a hash of command arguments without printing them),
  base/publish choice and, if ready, the full payload tree/index hashes.
  It does not certify a Git commit, whole repository contents, identity,
  policy permission or a signature from a builder.
- Install/build argv and explicit runtime pins are recognized, but the
  plan reports `external_steps_required` instead of readmitting old output.
  No bytes are prepared from such a plan. Static start commands and
  unsupported languages are refused. The plan is not a shell script.
- Without an explicit publish directory, look for an index in this order:
  `public → dist → build → www → html → .` inside the configured base.
  A chosen directory without a valid index is refused, never silently
  replaced with the next choice if it has unsafe evidence.
- This subset accepts **build-only** documents in a 64 KiB bounded YAML
  profile. No alternate deployment blocks, aliases, merge keys, explicit
  tags or duplicate fields. Timeout inputs use plain decimal seconds,
  and runtime version pins use ASCII numbers or supported aliases.
  Accepted syntax and behavior are cross-checked against pinned Python,
  not claimed for documents outside this profile.

## Output and verification boundary

Use small, stable, non-sensitive samples underneath a verified private
parent in `/tmp`, not a Git worktree or real deployment. Output must use a
new `noust-static-artifact-NAME` directory disjoint from the input.
The scanner uses bounded descriptor reads, refuses symlinks/hardlinks,
nonregular/unsafe entries, hidden files and unsupported payload types, and
requires a nonempty root `index.html`. Limits: 128 files, 2 MiB per file,
8 MiB in total. A repository-root payload does not include either build
document filename. Otherwise unknown or private payload entries are refused
rather than silently trimmed. Do not place credentials in public-looking
files; this is not a secret scanner.

Prepare recomputes the exact review, captures its verified bytes, and
copies only that capture. If the reviewed bytes changed or external steps
are required, the output root is not created. Provenance is written
only after independently checking the new private copy. A partial output
is not adopted, verified, or overwritten on retry. Verification requires
the expected review digest, the exact canonical record and a matching
independent read of the payload. These checks are not an atomic snapshot
of an actively changing input, and not authentication against the local
filesystem owner.

## Verification and parity limit

```sh
go test -race ./internal/staticbuild ./cmd/noust-static-prepare
go vet -race ./internal/staticbuild ./cmd/noust-static-prepare
```

The [46 pinned cases](../../internal/staticbuild/testdata/cases.json)
cover normalized config, argv, static key/language compatibility,
whole-block precedence, and directory/health decisions. The reference
oracle invokes named Python definitions in private short-lived fixtures;
it uses local PyYAML only in tests. See the internal package's README for
regeneration. Runtime selection/installation, sandboxed package builds,
dependency reuse, Git fetch/export, live artifact publication, tenant
authorization, deployment, migrations and rollback still need separately
verified Go implementations. The sample is not a complete Go backend.
