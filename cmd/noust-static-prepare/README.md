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
actual dependency-cache reuse, Git fetch/export, live artifact publication, tenant
authorization, deployment, migrations and rollback still need separately
verified Go implementations. The sample is not a complete Go backend.

## Inspect incremental reuse and stage a verified copy

This second workflow is intentionally a synthetic, disconnected build
profile. Use one owned `0700` temporary parent, a new
`noust-static-reuse-NAME` directory, and separate artifact and stage roots.
The reuse fixture contains `candidate/`, optional `active/` and a
`runtime.json` of explicit **fixture observations** (not host measurements).
The package lockfiles and dependency directory markers in both trees are
relative to the same effective build base. For example, after building the
Go command offline:

```sh
lab=$(mktemp -d /tmp/noust-reuse-demo.XXXXXXXX)
r=$lab/noust-static-reuse-demo
a=$lab/noust-static-artifact-demo
s=$lab/noust-static-stage-demo
mkdir -m 700 "$r" "$r/candidate"
cp -R cmd/noust-static-prepare/testdata/repo/. "$r/candidate/"
cat > "$r/candidate/noust.yaml" <<'YAML'
build:
  base_directory: apps/web
  publish_directory: dist
  cache: true
YAML
mkdir -p -m 700 "$r/active/apps/web/node_modules"
chmod 700 "$r/active"
printf 'synthetic lockfile\n' > "$r/candidate/apps/web/pnpm-lock.yaml"
cp "$r/candidate/apps/web/pnpm-lock.yaml" "$r/active/apps/web/pnpm-lock.yaml"
(umask 077; printf '{"node":"v22.7.0","pnpm":"9.9.1"}\n' > "$r/runtime.json")
cp "$r/runtime.json" "$r/active/apps/web/node_modules/.noust-runtime.json"

noust-static-prepare plan --root "$r/candidate"
# Review that plan and set BUILD to its review_sha256, then:
noust-static-prepare prepare --root "$r/candidate" --expect "$BUILD" --output "$a"
noust-static-prepare reuse-plan --root "$r" --bundle "$a" --build-expect "$BUILD"
# Only a stageable result is usable. Set REUSE to its separate reuse_review_sha256.
noust-static-prepare reuse-stage --root "$r" --bundle "$a" --build-expect "$BUILD" --expect "$REUSE" --output "$s"
noust-static-prepare verify-stage --root "$s" --expect "$REUSE"
```

`reuse-plan` without a bundle can identify the evidence or a rebuild but
cannot stage. `--no-cache` or an effective `build.cache: false` forces a
clean result before reading the old tree. No source tree or cache is
cleared. Input changes that leave the dependency decision eligible still
invalidate the old exact review when their bound evidence changes. A new
build/installation/runtime request, an unsafe dependency input, or an
unverified old bundle cannot silently fall back to old output.

Dependency eligibility is **not** authorization to copy dependencies or a
claim they made those output bytes. The Go stage only copies the publicly
selected subset of the independently compared prepared static bundle,
under a different, inaccessible-to-legacy release profile. It excludes
candidate-root output and recognized install/build manifests. It never sets
`current`, publishes a served receipt, or schedules an activation. The
private canonical handoff receipt is written last and binds the separate
reuse review, build review, artifact tree/index, and fresh root. An I/O
failure can leave an incomplete unserved root; it is not adopted, selected,
or automatically retried. Readback can verify without the original source,
depends on private local ownership, and does not certify a Git commit or
an untrusted producer.

## Remaining work before a like-for-like benchmark

An installed native build still needs exact Git/submodule/LFS and archive
source export, trusted runtime discovery and pinned identity, isolated
install/build/hooks with secret/env isolation and cancellation, full
dependency ownership/integrity and cache lifecycle (including clean
invalidation), durable runtime provenance, service/health gates and
selection/recovery. None of those are claimed here. A plan/refusal
fixture only tests the narrow decision and ready static bytes.

Only compare CPU and memory after equivalent Python and Go lifecycle
behavior is proven with the same fixtures, auth and job semantics. Run
paired repetitions on the same machine with the same CPU quota, dependency
and cache state, source, concurrency, health gates and latency accounting.
Measure idle, cold install, warm reuse, build, failure/recovery and ready
under equal traffic separately; include child processes and resource
limits (peak and steady process cgroup RSS/memory, total CPU time and
latency distribution, throughput and errors). The earlier snapshot-viewer
benchmark cannot establish the savings of a full replacement.
