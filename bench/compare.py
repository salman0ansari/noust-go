"""Paired Linux console read benchmark; see README.md. Aborts on any failed check."""

from __future__ import annotations

import argparse
import ctypes
import hashlib
import http.client
import importlib.metadata
import json
import math
import os
import platform
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from statistics import median

import psutil

HERE = Path(__file__).resolve().parent
BASE = "7dc982b8e1c8e5a472e2a0d538187e491637cc4e"
SOURCE = "399a32625c53d5071f235bbf24ac500c2c880de603a120947167231364be2868"
HOST = "127.0.0.1"
APP = "/api/apps/site01.example.test"
READS = ("/api/apps", APP, "/api/tags", APP + "/tags", APP + "/webhook/deliveries")
HISTORY = ("/api/deployments", "/api/deployments/2")
RATE = 35
IDLE = 5
SECONDS = 5
BURST = 700
SAMPLE = 0.025
clock = time.perf_counter


def digest(data):
    return hashlib.sha256(data).hexdigest()


def source_hash(root):
    h = hashlib.sha256()
    for f in sorted(root.rglob("*")):
        if f.is_file() and "__pycache__" not in f.parts and f.suffix != ".pyc":
            h.update(
                f.relative_to(root).as_posix().encode()
                + b"\0"
                + hashlib.sha256(f.read_bytes()).digest()
            )
    return h.hexdigest()


def env(home, source):
    # No inherited tokens, proxies, host binaries, shell profiles or user settings.
    return dict(
        HOME=str(home),
        NOUST_DATA_DIR=str(home),
        TMPDIR=str(home / "tmp"),
        PATH=str(home / "tmp"),
        TZ="UTC",
        PYTHONPATH=str(source),
        PYTHONNOUSERSITE="1",
        PYTHONHASHSEED="17",
    )


def private(path, value):
    with path.open("x") as f:
        f.write(value)
    path.chmod(0o600)


def prepare(work, source):
    seed = work / "seed"
    seed.mkdir()
    subprocess.run(
        [sys.executable, "-P", HERE / "seed.py"],
        cwd=seed,
        env=env(seed, source),
        stdin=subprocess.DEVNULL,
        check=True,
    )
    key = secrets.token_hex(32)
    token = "noust_" + secrets.token_urlsafe(32)
    private(seed / "config/web-secret", key)
    private(seed / "config/web-token", digest((token + key).encode()))
    private(seed / "token", token)
    return seed, token


def logical_json(value):
    # Match numeric 5.0 vs 5, but preserve false vs 0 and null vs empty list.
    if isinstance(value, list):
        return [logical_json(v) for v in value]
    if isinstance(value, dict):
        return {k: logical_json(v) for k, v in value.items()}
    return int(value) if isinstance(value, float) and value.is_integer() else value


def proof(path, body):
    record = json.loads(body)
    if path == "/api/apps":
        assert record["total"] == len(record["apps"]) == 12
        assert sorted(x["domain"] for x in record["apps"]) == [
            f"site{i:02}.example.test" for i in range(1, 13)
        ]
    elif path == APP:
        assert record["domain"] == "site01.example.test" and record["status"] == "static"
        assert record["last_deployment"]["id"] == 3
    elif path == "/api/tags":
        assert record["total"] == len(record["tags"]) == 3
    elif path == APP + "/tags":
        assert record["tags"] == ["blue", "static"]
    elif path == APP + "/webhook/deliveries":
        assert record["total"] == 1 and record["items"][0]["deployment_id"] == 3
    elif path == HISTORY[0]:
        assert record["total"] == len(record["items"]) == 36
        assert [x["id"] for x in record["items"]] == list(range(36, 0, -1))
    elif path == HISTORY[1]:
        assert record["id"] == 2 and record["status"] == "success"
    else:
        raise ValueError(path)
    return digest(json.dumps(logical_json(record), sort_keys=True, allow_nan=False).encode())


def get(conn, path, headers):
    start = clock()
    conn.request("GET", path, headers=headers)
    response = conn.getresponse()
    body = response.read()
    ms = (clock() - start) * 1000
    if response.status != 200 or response.headers.get_content_type() != "application/json":
        raise RuntimeError(
            f"{path} status={response.status} content type={response.headers.get_content_type()}"
        )
    if response.will_close:
        raise RuntimeError("HTTP keep-alive required")
    return body, ms


def process_clock(pid):
    clock_id = ctypes.c_int()
    rc = ctypes.CDLL(None).clock_getcpuclockid(pid, ctypes.byref(clock_id))
    if rc:
        raise OSError(rc, os.strerror(rc))
    return lambda: time.clock_gettime_ns(clock_id.value) / 1e9


def pinned_busy(core):
    ticks = psutil.cpu_times(percpu=True)[core]
    return ticks.user + ticks.nice + ticks.system + ticks.irq + ticks.softirq + ticks.steal


def percentile(values, q):
    return sorted(values)[math.ceil(len(values) * q) - 1]


class Meter:
    """One process, including all its threads; refuse mixed process trees."""

    def __init__(self, pid, cpu):
        self.proc = psutil.Process(pid)
        self.cpu = cpu
        self.read = process_clock(pid)

    def snapshot(self):
        if self.proc.children(recursive=True):
            raise RuntimeError("unexpected subprocess")
        times = self.proc.cpu_times()
        if times.children_user or times.children_system:
            raise RuntimeError("nonzero reaped subprocess CPU")
        if self.proc.cpu_affinity() != [self.cpu]:
            raise RuntimeError("server affinity changed")
        return self.proc.memory_info().rss / 2**20

    def high_water(self):
        for line in Path(f"/proc/{self.proc.pid}/status").read_text().splitlines():
            if line.startswith("VmHWM:"):
                return int(line.split()[1]) / 1024
        raise RuntimeError("Linux VmHWM unavailable")

    def phase(self, action):
        rss = [self.snapshot()]
        stop = threading.Event()
        errors = []

        def monitor():
            while not stop.wait(SAMPLE):
                try:
                    rss.append(self.snapshot())
                except Exception as exc:
                    errors.append(exc)
                    return

        worker = threading.Thread(target=monitor, daemon=True)
        worker.start()
        try:
            busy = pinned_busy(self.cpu)
            start = clock()
            cpu_start = self.read()
            result = action() or {}
            cpu_s = self.read() - cpu_start
            elapsed = clock() - start
            busy = pinned_busy(self.cpu) - busy
        finally:
            stop.set()
            worker.join()
        if errors:
            raise errors[0]
        rss.append(self.snapshot())
        result.update(
            wall_s=elapsed,
            cpu_s=cpu_s,
            cpu_one_core_pct=100 * cpu_s / elapsed,
            samples=len(rss),
            rss_median_mib=median(rss),
            rss_last_mib=rss[-1],
            rss_sample_peak_mib=max(rss),
            vmhwm_so_far_mib=self.high_water(),
            pinned_cpu_other_s_estimate=max(0.0, busy - cpu_s),
        )
        if result.get("requests"):
            result["rps"] = result["requests"] / elapsed
            result["cpu_ms_per_request"] = cpu_s * 1000 / result["requests"]
        return result


def quiet(meter):
    # Exclude background OpenAPI calculation on Python; identical rule on Go.
    for _ in range(80):
        t, cpu = clock(), meter.read()
        time.sleep(1.5)
        if (meter.read() - cpu) / (clock() - t) < 0.05:
            return
    raise RuntimeError("server did not settle")


def workload(conn, headers, bodies, count, rate):
    by_route = {route: [] for route in bodies}
    latencies = []
    routes = list(bodies)
    t0 = clock()
    late_ms = 0
    sock = conn.sock
    received = 0
    for i in range(count):
        if rate:
            target = t0 + i / rate
            time.sleep(max(0, target - clock()))
            late_ms = max(late_ms, (clock() - target) * 1000)
        route = routes[i % len(routes)]
        body, ms = get(conn, route, headers)
        # Match each response byte-for-byte to its semantically checked version.
        if body != bodies[route] and proof(route, body) != proof(route, bodies[route]):
            raise RuntimeError(f"{route}: response changed")
        if conn.sock is not sock:
            raise RuntimeError("connection replaced mid-phase")
        by_route[route].append(ms)
        received += len(body)
        latencies.append(ms)
    if rate:
        time.sleep(max(0, t0 + count / rate - clock()))
    return dict(
        requests=count,
        errors=0,
        payload_bytes=received,
        max_send_lag_ms=late_ms,
        p50_ms=median(latencies),
        p95_ms=percentile(latencies, 0.95),
        by_route={
            k: dict(count=len(v), p50_ms=median(v), p95_ms=percentile(v, 0.95))
            for k, v in by_route.items()
        },
    )


def benchmark(opts, impl, seed, token, home):
    shutil.copytree(seed, home)
    with socket.socket() as s:
        s.bind((HOST, 0))
        port = s.getsockname()[1]
    common = ["web", "start", "--host", HOST, "--port", str(port)]
    args = (
        [sys.executable, "-P", "-m", "noust", *common, "--under-systemd"]
        if impl == "python"
        else [opts.go, *common, "--token-file", home / "token"]
    )
    headers = {"Authorization": "Bearer " + token, "Accept": "application/json"}
    with tempfile.TemporaryFile(dir=home) as log:
        launched = clock()
        proc = subprocess.Popen(
            args,
            stdin=subprocess.DEVNULL,
            stdout=log,
            stderr=log,
            cwd=home,
            env=env(home, opts.python_src),
            preexec_fn=lambda: os.sched_setaffinity(0, {opts.cpu}),
        )
        try:
            meter = Meter(proc.pid, opts.cpu)
            conn = http.client.HTTPConnection(HOST, port, timeout=15)
            while True:
                if proc.poll() is not None or clock() - launched > 90:
                    raise RuntimeError(f"{impl} startup failed; exit={proc.returncode}")
                try:
                    conn.connect()
                    break
                except ConnectionRefusedError:
                    time.sleep(0.01)
            body, _ = get(conn, "/health", {})
            if json.loads(body).get("status") != "healthy":
                raise RuntimeError("readiness response was not healthy")
            conn.close()
            ready = clock() - launched
            quiet(meter)
            with_conn = http.client.HTTPConnection(HOST, port, timeout=15)
            bodies = {}
            proofs = {}
            for route in opts.routes:
                body, _ = get(with_conn, route, headers)
                proofs[route] = proof(route, body)
                bodies[route] = body
            workload(with_conn, headers, bodies, len(bodies) * 2, 0)
            with_conn.close()
            quiet(meter)
            result = dict(
                impl=impl,
                ready_s=ready,
                settled_s=clock() - launched,
                pre_idle_cpu_s=meter.read(),
                pre_idle_vmhwm_mib=meter.high_water(),
                semantic_sha256=proofs,
                idle=meter.phase(lambda: time.sleep(IDLE)),
            )
            conn = http.client.HTTPConnection(HOST, port, timeout=15)
            conn.connect()
            result["paced"] = meter.phase(
                lambda: workload(conn, headers, bodies, RATE * SECONDS, RATE)
            )
            result["burst"] = meter.phase(lambda: workload(conn, headers, bodies, BURST, 0))
            conn.close()
            return result
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
                    raise
            if proc.returncode not in {0, -15, 143}:
                raise RuntimeError(f"{impl} exited {proc.returncode}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--python-src", type=Path, required=True, help="archived baseline src/")
    parser.add_argument("--go", type=Path, help="built binary; omit for Python-only preflight")
    parser.add_argument("--revision", help="measured Go checkout revision")
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--history", action="store_true", help="also require exact deployment JSON")
    parser.add_argument("--repeats", type=int, default=4)
    cpus = sorted(os.sched_getaffinity(0))
    parser.add_argument("--cpu", type=int, default=cpus[-1])
    parser.add_argument("--client-cpu", type=int, default=cpus[0])
    opts = parser.parse_args()
    if os.geteuid() == 0 or not __debug__:
        parser.error("Use a non-root account and leave assertions enabled")
    if opts.cpu not in cpus or opts.client_cpu not in cpus or opts.cpu == opts.client_cpu:
        parser.error("Two distinct schedulable CPUs required")
    if opts.out.exists() or opts.repeats < 1:
        parser.error("Choose a new output file and at least one trial")
    if opts.go:
        opts.go = opts.go.resolve(strict=True)
        if not opts.revision:
            parser.error("--revision required for paired measurements")
    opts.routes = READS + (HISTORY if opts.history else ())
    opts.python_src = opts.python_src.resolve(strict=True)
    if source_hash(opts.python_src) != SOURCE:
        parser.error("Archive the pinned baseline's src/ directory; source hash mismatch")
    os.umask(0o077)
    os.sched_setaffinity(0, {opts.client_cpu})
    order = []
    for i in range(opts.repeats):
        pair = ["python", "go"] if opts.go else ["python"]
        order += pair[::-1] if i % 2 else pair
    metadata = dict(
        python_source=BASE,
        python_src_hash=SOURCE,
        python=platform.python_version(),
        python_sqlite=sqlite3.sqlite_version,
        go_revision=opts.revision,
        go_sha256=digest(opts.go.read_bytes()) if opts.go else None,
        dependencies={d.name: d.version for d in importlib.metadata.distributions()},
        scripts={p.name: digest(p.read_bytes()) for p in [Path(__file__), HERE / "seed.py"]},
        kernel=platform.release(),
        machine=platform.machine(),
        cpu_model=next(
            (
                line.split(":", 1)[1].strip()
                for line in Path("/proc/cpuinfo").read_text().splitlines()
                if line.startswith("model name")
            ),
            None,
        ),
        cpus_visible=cpus,
        cpu=opts.cpu,
        client_cpu=opts.client_cpu,
        cgroup_cpu_max=Path("/sys/fs/cgroup/cpu.max").read_text().strip()
        if Path("/sys/fs/cgroup/cpu.max").exists()
        else None,
        rate=RATE,
        order=order,
        sample_target_s=SAMPLE,
        routes=opts.routes,
    )
    data = dict(metadata=metadata, trials=[], complete=False)
    with tempfile.TemporaryDirectory(prefix="noust-pair-") as wd:
        work = Path(wd).resolve()
        seed, token = prepare(work, opts.python_src)
        metadata["fixture_sha256"] = digest((seed / "state/noust.db").read_bytes())
        for n, impl in enumerate(order):
            print(f"Trial {n + 1}/{len(order)}: {impl}", flush=True)
            result = benchmark(opts, impl, seed, token, work / str(n))
            if data["trials"]:
                reference = data["trials"][0]["semantic_sha256"]
                changed = [k for k in reference if result["semantic_sha256"][k] != reference[k]]
                if changed:
                    raise RuntimeError(f"JSON mismatch: {changed}; no comparison")
            data["trials"].append(result)
            data["complete"] = n == len(order) - 1
            opts.out.write_text(json.dumps(data, indent=2) + "\n")
            print(
                f"Idle {result['idle']['rss_median_mib']:.2f} MiB, "
                f"paced {result['paced']['cpu_one_core_pct']:.2f}% CPU, "
                f"burst {result['burst']['rps']:.2f} req/s",
                flush=True,
            )


if __name__ == "__main__":
    main()
