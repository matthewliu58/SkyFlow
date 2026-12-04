"""Synthetic inputs for the exp4 figures.

Four CSVs, one per measurement the experiment produces. They exist so the figures can
be laid out before a single real burst is replayed; every number here is invented and
must be replaced by a real run before the figures go into the paper.

    burst-trace.csv         time_s,offered_load            normalised demand (1.0 = link capacity)
    lifecycle-events.csv    time_s,state,vms               FSM state per segment
    react-runs.csv          strategy,burst_id,detect_s,provision_s,bootstrap_s,register_s,usable_s
    retention-sweep.csv     strategy,t0_min,latency_p50_s,latency_p95_s,cost_usd,cold_starts

All generators take a seed, so ``--write-demo`` is reproducible.
"""

from __future__ import annotations

import csv
import random
from pathlib import Path

# One 40-minute experiment window at 10 s resolution, three bursts.
T_END = 2400.0
DT = 10.0
BASE_LOAD = 0.45
PEAK_LOAD = 1.28
BURSTS = ((600.0, 780.0), (1300.0, 1520.0), (2060.0, 2200.0))

# FSM segments: (start_s, end_s, state, live VMs). Burst 1 pays one cold start and
# parks the VM; bursts 2 and 3 wake that same VM and add one temporary instance that
# is released again afterwards, so the VM count returns to the dormant baseline.
SEGMENTS = (
    (0.0, 560.0, "INACTIVE", 0),
    (560.0, 600.0, "SCALING", 0),
    (600.0, 780.0, "TRIGGERED", 1),
    (780.0, 1290.0, "DORMANT", 1),
    (1290.0, 1330.0, "TRIGGERED", 1),
    (1330.0, 1520.0, "TRIGGERED", 2),
    (1520.0, 1560.0, "RELEASING", 2),
    (1560.0, 2050.0, "DORMANT", 1),
    (2050.0, 2090.0, "TRIGGERED", 1),
    (2090.0, 2200.0, "TRIGGERED", 2),
    (2200.0, 2240.0, "RELEASING", 2),
    (2240.0, 2400.0, "DORMANT", 1),
)

N_BURSTS = 20


def _write(path: Path, header, rows) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(header)
        writer.writerows(rows)
    print(f"wrote {path}")


def write_timeline(data_dir: Path, seed: int = 7) -> None:
    """Demand trace and the FSM segments of one experiment window."""
    rng = random.Random(seed)
    rows = []
    t = 0.0
    while t <= T_END:
        load = BASE_LOAD + rng.uniform(-0.03, 0.03)
        for start, end in BURSTS:
            if start <= t <= end:
                # Triangular rise/fall so the ramp is visible at 10 s resolution.
                mid = (start + end) / 2.0
                half = (end - start) / 2.0
                ramp = 1.0 - abs(t - mid) / half
                load = BASE_LOAD + (PEAK_LOAD - BASE_LOAD) * ramp
                load += rng.uniform(-0.02, 0.02)
                break
        rows.append((f"{t:.0f}", f"{load:.3f}"))
        t += DT
    _write(data_dir / "burst-trace.csv", ("time_s", "offered_load"), rows)

    events = [(f"{a:.0f}", state, vms) for a, _b, state, vms in SEGMENTS]
    _write(data_dir / "lifecycle-events.csv", ("time_s", "state", "vms"), events)


def write_react_runs(data_dir: Path, seed: int = 11) -> None:
    """Per-burst phase timings for the two strategies.

    ``detect`` is drawn once per burst and shared by both strategies: the control loop
    period is the same, so that phase must not look cheaper for dormant reuse.
    ``bootstrap`` is zero for dormant reuse - that is the whole point.
    """
    rng = random.Random(seed)
    rows = []
    for burst in range(1, N_BURSTS + 1):
        detect = rng.uniform(16.0, 44.0)
        register = rng.uniform(2.5, 7.0)
        usable = rng.uniform(3.0, 11.0)
        rows.append(
            (
                "Cold start",
                burst,
                f"{detect:.1f}",
                f"{rng.uniform(44.0, 72.0):.1f}",
                f"{rng.uniform(52.0, 88.0):.1f}",
                f"{register:.1f}",
                f"{usable:.1f}",
            )
        )
        rows.append(
            (
                "Dormant reuse",
                burst,
                f"{detect:.1f}",
                f"{rng.uniform(7.0, 18.0):.1f}",
                "0.0",
                f"{register:.1f}",
                f"{usable:.1f}",
            )
        )
    _write(
        data_dir / "react-runs.csv",
        ("strategy", "burst_id", "detect_s", "provision_s", "bootstrap_s", "register_s", "usable_s"),
        rows,
    )


def write_retention_sweep(data_dir: Path) -> None:
    """One row per T0 setting, plus the static over-provision reference point.

    Only T0 moves; decay and permanent threshold are fixed. The trajectory saturates
    around T0 = 10 min: latency barely improves while idle cost keeps growing.
    """
    t0 = (0, 1, 2, 5, 10, 20, 40)
    p50 = (208, 121, 88, 64, 53, 48, 46)
    p95 = (318, 196, 148, 112, 94, 87, 83)
    cost = (12.0, 13.4, 15.7, 19.3, 25.1, 34.6, 49.2)
    cold = (41, 27, 19, 13, 9, 7, 6)
    rows = [("SkyFlow", v, p, q, c, k) for v, p, q, c, k in zip(t0, p50, p95, cost, cold)]
    rows.append(("Static over-provision", "", "44", "78", "66.5", "0"))
    _write(
        data_dir / "retention-sweep.csv",
        ("strategy", "t0_min", "latency_p50_s", "latency_p95_s", "cost_usd", "cold_starts"),
        rows,
    )


def write_all(data_dir: Path) -> None:
    write_timeline(data_dir)
    write_react_runs(data_dir)
    write_retention_sweep(data_dir)
