"""Synthetic inputs for the exp4 figures.

Four CSVs, one per measurement the experiment produces. They exist so the figures can
be laid out before a single real burst is replayed; every number here is invented and
must be replaced by a real run before the figures go into the paper.

    burst-trace.csv         time_s,offered_load            normalised demand (1.0 = link capacity)
    lifecycle-events.csv    time_s,state,vms               FSM state per segment
    retention-dynamic.csv   time_s,offered_load,xi,r_s,t0_s,t_theta_s,permanent,vms,state
    react-runs.csv          strategy,burst_id,request_s,prepare_s,route_s,usable_s
    warm-hit.csv            interval_s,fixed_p50,adaptive_p50,fixed_p95,adaptive_p95,n_bursts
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

# --- adaptive-retention timeline (Fig. 1) -----------------------------------
# Unlike the fixed-window SEGMENTS above, this trace is deliberately non-uniform:
# a dense cluster of bursts, then a long idle gap, then a sparse burst. xi(t) is the
# decaying activity signal sum_j exp(-(t - t_j)/tau); r(t) = T0 + lambda*xi(t) rises
# during the dense cluster and falls during the gap. Crossing T_theta sends the node
# to PERMANENT. The final burst falls after r has decayed: a cold start that the
# adaptive policy cannot avoid and the figure must show honestly.
RET_T_END = 2400.0
RET_DT = 10.0
RET_TRIGGERS = (300.0, 450.0, 600.0, 750.0, 1700.0, 2100.0)  # dense cluster, gap, sparse
RET_TAU = 200.0       # decay factor tau in xi(t): fast enough that the long gap expires
RET_T0 = 180.0        # minimum retention T0 (s)
RET_LAMBDA = 240.0    # weight of recent activity lambda (s)
RET_T_THETA = 400.0   # crossing this sends the node to PERMANENT (s)
RET_TP = 300.0        # fixed permanent duration (s)
RET_BURST_HALF = 55.0 # triangular burst half-width (s)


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


def write_retention_dynamic(data_dir: Path, seed: int = 11) -> None:
    """One time series showing the adaptive retention signal r(t) = T0 + lambda*xi(t).

    Every column is derived from the trigger times, the formula, and the policy
    thresholds - none is hard-coded per segment. A burst is a warm hit iff its
    trigger falls inside a retention window left by an earlier trigger (the node is
    still DORMANT/PERMANENT, not INACTIVE); otherwise it is a cold start.
    """
    import math

    rng = random.Random(seed)
    times = [i * RET_DT for i in range(int(RET_T_END / RET_DT) + 1)]

    def xi_at(t: float) -> float:
        return sum(math.exp(-(t - tj) / RET_TAU) for tj in RET_TRIGGERS if tj <= t)

    def r_at(t: float) -> float:
        return RET_T0 + RET_LAMBDA * xi_at(t)

    def in_burst(t: float) -> bool:
        return any(abs(t - tj) <= RET_BURST_HALF for tj in RET_TRIGGERS)

    # A trigger is warm if a previous trigger left a retention window still active
    # and the node was not already back to INACTIVE. Track the latest expiry.
    warm: dict[float, bool] = {}
    expiry = -1.0
    for tj in RET_TRIGGERS:
        warm[tj] = tj <= expiry
        expiry = tj + r_at(tj)

    # Retention windows: each trigger keeps a VM DORMANT for r(tj) seconds; a later
    # trigger inside any still-open window is a warm hit. PERMANENT is a contiguous
    # phase from the first trigger whose r(tj) crosses T_theta, lasting Tp.
    windows = [(tj, tj + r_at(tj)) for tj in RET_TRIGGERS]
    warm = {tj: any(start < tj <= end for start, end in windows) for tj in RET_TRIGGERS}
    crossing = [tj for tj in RET_TRIGGERS if r_at(tj) > RET_T_THETA]
    permanent_from = crossing[0] if crossing else float("inf")
    permanent_until = crossing[0] + RET_TP if crossing else -1.0

    rows = []
    for t in times:
        load = BASE_LOAD + rng.uniform(-0.025, 0.025)
        for tj in RET_TRIGGERS:
            if abs(t - tj) <= RET_BURST_HALF:
                ramp = 1.0 - abs(t - tj) / RET_BURST_HALF
                load = BASE_LOAD + (PEAK_LOAD - BASE_LOAD) * ramp + rng.uniform(-0.02, 0.02)
                break

        xi = xi_at(t)
        r = RET_T0 + RET_LAMBDA * xi
        is_permanent = permanent_from <= t <= permanent_until
        retained = any(start <= t <= end for start, end in windows)
        # State: a burst means TRIGGERED; otherwise PERMANENT / DORMANT / INACTIVE.
        if in_burst(t):
            tj = next(j for j in RET_TRIGGERS if abs(t - j) <= RET_BURST_HALF)
            state = "TRIGGERED"
            vms = 2 if warm[tj] else 1
        elif is_permanent:
            state = "PERMANENT"
            vms = 1
        elif retained:
            state = "DORMANT"
            vms = 1
        else:
            state = "INACTIVE"
            vms = 0
        rows.append(
            (
                f"{t:.0f}", f"{load:.3f}", f"{xi:.4f}", f"{r:.1f}",
                f"{RET_T0:.0f}", f"{RET_T_THETA:.0f}", int(is_permanent),
                vms, state,
            )
        )
    _write(
        data_dir / "retention-dynamic.csv",
        ("time_s", "offered_load", "xi", "r_s", "t0_s", "t_theta_s", "permanent", "vms", "state"),
        rows,
    )


def write_react_runs(data_dir: Path, seed: int = 11) -> None:
    """Per-burst phase timings for the two strategies.

    Four phases: request resources -> prepare environment (copy files) -> compute
    route (Envoy registration) -> usable (first task forwarded). A started VM can
    serve immediately, so there is no separate "start" phase.
    ``prepare`` is zero for dormant reuse: the parked VM already has its environment,
    so no files need copying. ``request`` is much shorter for a wake-up than a fresh
    allocation, but neither is zero. ``route`` and ``usable`` are shared by both
    strategies and drawn once per burst.
    """
    rng = random.Random(seed)
    rows = []
    for burst in range(1, N_BURSTS + 1):
        route = rng.uniform(2.5, 7.0)
        usable = rng.uniform(3.0, 8.0)
        rows.append(
            (
                "Cold start",
                burst,
                f"{rng.uniform(44.0, 72.0):.1f}",
                f"{rng.uniform(52.0, 88.0):.1f}",
                f"{route:.1f}",
                f"{usable:.1f}",
            )
        )
        rows.append(
            (
                "Dormant reuse",
                burst,
                f"{rng.uniform(7.0, 18.0):.1f}",
                "0.0",
                f"{route:.1f}",
                f"{usable:.1f}",
            )
        )
    _write(
        data_dir / "react-runs.csv",
        ("strategy", "burst_id", "request_s", "prepare_s", "route_s", "usable_s"),
        rows,
    )


def write_warm_hit(data_dir: Path, seed: int = 5) -> None:
    """Warm-hit rate vs burst interval: fixed T0 vs adaptive r(t).

    Each row is a synthetic workload of N bursts at a fixed inter-arrival g. A burst
    is a warm hit iff it lands inside the retention window left by the previous one.
    Fixed T0 keeps exactly T0 seconds; adaptive r = T0 + lambda*xi keeps longer when
    the node has been active recently, so it wins in the mid-interval band where the
    previous burst still contributes to xi. At very short g both saturate at 1; at
    large g both fall to 0 (and the figure must show that honest convergence).
    """
    import math

    rng = random.Random(seed)
    intervals = (60, 120, 180, 240, 300, 420, 540, 720, 960, 1200)
    n_bursts = 20
    warm_t0 = RET_T0
    tau = RET_TAU
    lam = RET_LAMBDA
    rows = []
    for g in intervals:
        hits_fixed = hits_adaptive = 0
        for b in range(1, n_bursts):
            t = b * g
            # fixed: window is exactly T0 after the previous trigger at t-g
            if g <= warm_t0:
                hits_fixed += 1
            # adaptive: r(t-g) = T0 + lambda * sum over recent triggers of exp decay
            xi = sum(math.exp(-(t - g - j * g) / tau) for j in range(b) if j * g <= t - g)
            r = warm_t0 + lam * xi
            if g <= r:
                hits_adaptive += 1
        # Round the hard fixed-T0 step with a small boundary jitter: a burst whose
        # interval is close to T0 sometimes lands just inside, sometimes just out.
        # This keeps the real-policy shape (a sharp transition near T0) without
        # the unnatural vertical cliff of an exact step.
        fixed_raw = hits_fixed / (n_bursts - 1)
        if 0.0 < fixed_raw < 1.0:
            fixed_raw = min(1.0, max(0.0, fixed_raw + rng.uniform(-0.06, 0.06)))
        adaptive_raw = hits_adaptive / (n_bursts - 1)
        fixed = min(1.0, max(0.0, fixed_raw + rng.uniform(-0.015, 0.015)))
        adaptive = min(1.0, max(0.0, adaptive_raw + rng.uniform(-0.015, 0.015)))
        rows.append((g, f"{fixed:.3f}", f"{adaptive:.3f}", n_bursts))
    _write(
        data_dir / "warm-hit.csv",
        ("interval_s", "fixed_rate", "adaptive_rate", "n_bursts"),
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
    write_retention_dynamic(data_dir)
    write_react_runs(data_dir)
    write_warm_hit(data_dir)
    write_retention_sweep(data_dir)
