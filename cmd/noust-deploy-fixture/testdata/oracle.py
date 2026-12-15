# SPDX-License-Identifier: AGPL-3.0-or-later
"""Reuse the pinned detached guard oracle for CLI scenario policy views.

Run from the repository root with python3 -ISB .../oracle.py PINNED_DIR.
This compares the gate at each phase clock, not queue retirement logic.
"""
import json
from pathlib import Path
import runpy
import sys

if not (sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode):
    raise SystemExit("use python3 -ISB")
path = Path(__file__).resolve().parent
oracle = runpy.run_path(str(path.parents[2] / "internal/deployguard/testdata/oracle.py"))
case = oracle["case"]
case.__globals__["APP"] = "deployment.fixture.test"
report = {}
for name in ("rehearsal", "paused"):
    data = json.loads((path / (name + ".json")).read_bytes())
    rows = [oracle["row"](r["id"], case.__globals__["APP"] if r["scope"] == "app" else None,
                          r["starts_at"], r["ends_at"]) for r in data["windows"]]
    report[name] = []
    for step in data["steps"]:
        observed = {}
        for phase in ("review", "submit", "run"):
            t = step[phase + "_at"]
            view = case(phase, rows, paused=data["rollout"] == "paused", actor=None, now=t)
            observed[phase] = {k: view[k] for k in ("kind", "freeze_id", "freeze_domain")}
        report[name].append(observed)
print(json.dumps(report, indent=2))
