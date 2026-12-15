# Noust console read benchmark

This measures **two server processes serving the same authenticated JSON**, not
language speed in isolation. Noust 4.3.0 starts the full FastAPI application and
its in-process workers. The Go reader serves an immutable SQLite snapshot. Even
when the payloads are identical, different amounts of background work, security
middleware, and database handling contribute to the result. Do not extrapolate
to a full migration, a monitor daemon, live deployments, or production capacity.

## Run on Linux

Use a disposable, unprivileged account with at least two schedulable CPUs,
Python 3.12, a trusted local checkout containing the baseline commit, and a
locally built Go binary. No existing Noust data or server is required. From
the candidate checkout with a fresh work directory:

```bash
work=$(mktemp -d)
git archive 7dc982b8e1c8e5a472e2a0d538187e491637cc4e src | tar -x -C "$work"
python3.12 -m venv "$work/venv"
"$work/venv/bin/python" -m pip install --only-binary=:all: -r bench/requirements.lock
"$work/venv/bin/python" -I bench/compare.py \
  --python-src "$work/src" --go /absolute/path/to/noust-go \
  --revision "$(git rev-parse HEAD)" --history --repeats 4 --out results.json
```

Use a clean checkout and the binary compiled from that revision. The runner
records the executable digest; the revision is supplied, not inferred. It
verifies the archived source digest, ignoring Python bytecode. Omit both
`--go` and `--revision` for a Python-only preflight. The optional `--cpu` and
`--client-cpu` select two distinct Linux CPU IDs. Defaults: last and first
available. Do not run other builds while measuring. The shared host is not
CPU-isolated. Unavailable cgroup quotas are recorded as null.

## Method and validity

* Once per experiment the pinned Python store builds a disposable schema-v18
  inventory of 12 fictitious static sites, 24 tag assignments, and 36 finished
  deployments. Each process starts with a fresh copy of that same private
  directory, including one random ephemeral master credential. No credential
  is passed in argv or saved in the result. Both servers bind to loopback on
  an unused port. No service manager, shell script or nonlocal server is used.
* Python runs `python -P -m noust web start --host 127.0.0.1 --port PORT --under-systemd`.
  The last flag selects an existing token and foreground execution without a PID
  file; no unit is installed or started. Go runs `noust-go web start --host
  127.0.0.1 --port PORT --token-file FILE` on the same data layout.
* Each repetition is one fresh Python/Go pair. Even-numbered pairs reverse that
  order. Readiness via `/health` is not part of the workload. The client waits
  for a 1.5 s window below 5% of one CPU both before and after warming each
  endpoint three times. This excludes the Python OpenAPI build from steady
  load. Startup times include cached files and polling at 10 ms granularity.
* Five seconds idle, then 175 sequential GETs paced to 35/s over five seconds,
  then 700 unconstrained sequential GETs, using a single HTTP/1.1 keep-alive
  connection across both load phases. Paced dispatch catches up after delays;
  the maximum send lag is recorded. Burst throughput includes local client
  overhead; it is not a concurrency limit. Both use equal round-robin weights.
* Routes: app list, app detail, tag list, app tags, webhook deliveries. With
  `--history`, also deployment list and deployment detail. Full paths and
  per-route timings are in the JSON. All responses must be 200 JSON with the
  expected synthetic content. Each is compared to the warm response, and
  canonical full-body SHA-256 digests must match across runs, ignoring object
  key order, whitespace and integral number spelling only. Failures abort the
  run rather than count a fast error as useful work. Report only complete
  results, and do not mix five-route and seven-route measurements.
* CPU seconds use the Linux process CPU clock across all threads; 100% equals
  one allocated logical CPU. RSS is sampled via procfs at approximately 25 ms
  plus phase boundaries. Linux VmHWM is the lifetime peak so far, **not** a
  per-phase peak. A process tree with observed children or nonzero reaped-child
  CPU is rejected rather than silently omitting that work. Neither the driver
  nor the host is charged to the server. The separate estimate for other CPU
  activity is coarse; do not subtract it from process CPU time.
* Report medians across trials and inspect variation, especially for short idle
  windows. Per-trial p50 is the median and p95 is nearest-rank, measured from
  sending the request through fully reading the body, excluding validation.
