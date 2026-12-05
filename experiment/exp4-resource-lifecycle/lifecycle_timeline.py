#!/usr/bin/env python3
"""Fig. 1 - node resource lifecycle: scale out, sleep, release.

    top     r(t) = T0 + lambda*xi(t), the retention window. It rises during a burst
            cluster and decays in the idle gap. Each burst is tagged warm (a VM was
            still retained) or cold (the window had expired).
    bottom  a three-colour state strip: Active / Dormant / Inactive -- the node scales
            out to serve a burst, sleeps with a VM kept when r is still high, and
            releases it once r decays.

The internal signals (xi, T_theta, PERMANENT) are left to the text.

    python lifecycle_timeline.py --write-demo
    python lifecycle_timeline.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import matplotlib.pyplot as plt
from matplotlib.patches import Patch

import demo_data
import figure_style as fs

WARM, COLD = fs.DORMANT, fs.COLD
# Five FSM states collapsed to the three the paper names: ACTIVE / DORMANT / INACTIVE.
STATE_GROUP = {
    "SCALING": "ACTIVE", "TRIGGERED": "ACTIVE",
    "DORMANT": "DORMANT", "PERMANENT": "DORMANT",
    "INACTIVE": "INACTIVE", "RELEASING": "INACTIVE",
}
GROUP_COLOR = {
    "ACTIVE": fs.STATE_COLORS["TRIGGERED"],
    "DORMANT": fs.DORMANT,
    "INACTIVE": "#FFFFFF",
}


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def bursts_of(t: list[float], load: list[float]) -> list[tuple[float, float]]:
    out: list[tuple[float, float]] = []
    start = None
    for ti, li in zip(t, load):
        if li > 1.0 and start is None:
            start = ti
        elif li <= 1.0 and start is not None:
            out.append((start, ti))
            start = None
    if start is not None:
        out.append((start, t[-1]))
    return out


def state_segments(states: list[str]) -> list[tuple[int, int, str]]:
    out: list[tuple[int, int, str]] = []
    start = 0
    for i in range(1, len(states) + 1):
        if i == len(states) or states[i] != states[start]:
            out.append((start, i, states[start]))
            start = i
    return out


def draw(rows: list[dict], out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, (ax_ret, ax_state) = plt.subplots(
        2, 1, figsize=(width, height), sharex=True,
        gridspec_kw={"height_ratios": [2.0, 1.0]},
    )
    for ax in (ax_ret, ax_state):
        fs.full_frame(ax)

    t = [float(r["time_s"]) for r in rows]
    load = [float(r["offered_load"]) for r in rows]
    r_s = [float(r["r_s"]) for r in rows]
    t0 = float(rows[0]["t0_s"])
    vms = [int(r["vms"]) for r in rows]
    states = [STATE_GROUP[r["state"]] for r in rows]

    bursts = bursts_of(t, load)
    burst_tags: list[tuple[float, str]] = []
    for a, b in bursts:
        ia = min(range(len(t)), key=lambda i: abs(t[i] - a))
        ib = min(range(len(t)), key=lambda i: abs(t[i] - b))
        burst_tags.append(((a + b) / 2, "warm" if max(vms[ia:ib + 1]) >= 2 else "cold"))

    # --- retention: r(t) rises in a burst cluster, decays in the gap ---------------
    ax_ret.fill_between(t, t0, r_s, color=fs.DORMANT, alpha=0.15, lw=0, zorder=1)
    ax_ret.plot(t, r_s, color=fs.INK, lw=1.8, zorder=3)
    ax_ret.axhline(t0, color=fs.MUTED, lw=1.0, ls="--", zorder=2)
    ax_ret.text(t[0] + 20, t0 - 30, "T0", fontsize=8.4, color=fs.MUTED, ha="left")
    ax_ret.text(1000, 450, "r(t) = T0 + λ·ξ(t)", fontsize=8.6, color=fs.INK)

    ymax = max(r_s) * 1.30
    y_tag = ymax * 0.90
    warm_seen = 0
    for center, tag in burst_tags:
        skip = False
        if tag == "warm":
            warm_seen += 1
            skip = warm_seen <= 2  # drop the first two warm labels; keep their lines
        if not skip:
            ax_ret.text(center, y_tag, tag, ha="center", va="top", fontsize=7.4,
                        color=WARM if tag == "warm" else COLD, fontweight="bold")
        ax_ret.axvline(center, color=WARM if tag == "warm" else COLD,
                       lw=0.9, alpha=0.55, zorder=2)

    ax_ret.set_ylim(0, ymax)
    ax_ret.set_ylabel("Retention r(t) (s)")
    ax_ret.yaxis.set_label_coords(-0.085, 0.5)

    # --- node state: three colours, no VM step line, no state names ----------------
    for i, j, group in state_segments(states):
        a, b = t[i], t[j - 1]
        ax_state.broken_barh(
            [(a, b - a + (t[1] - t[0]))], (0, 1),
            facecolors=GROUP_COLOR[group], edgecolors=fs.INK, linewidth=0.5,
        )
    ax_state.set_ylim(0, 1)
    ax_state.set_yticks([])
    ax_state.set_ylabel("Node state")
    ax_state.yaxis.set_label_coords(-0.085, 0.5)
    ax_state.set_xlabel("Time (s)")
    ax_state.set_xlim(t[0], t[-1])

    handles = [
        Patch(facecolor=GROUP_COLOR["INACTIVE"], edgecolor=fs.INK, label="INACTIVE"),
        Patch(facecolor=GROUP_COLOR["DORMANT"], edgecolor=fs.INK, label="DORMANT"),
        Patch(facecolor=GROUP_COLOR["ACTIVE"], edgecolor=fs.INK, label="ACTIVE"),
        plt.Line2D([0], [0], color=WARM, lw=1.2, label="warm hit"),
        plt.Line2D([0], [0], color=COLD, lw=1.2, label="cold start"),
    ]
    fig.legend(handles=handles, loc="upper center", bbox_to_anchor=(0.5, 1.005),
               ncol=5, fontsize=8.6, handlelength=1.5, frameon=False)

    fig.subplots_adjust(left=0.135, right=0.965, bottom=0.11, top=0.90, hspace=0.18)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/fig1-lifecycle-timeline")
    parser.add_argument("--write-demo", action="store_true",
                        help="regenerate the synthetic CSVs before drawing")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.2)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)

    path = data_dir / "retention-dynamic.csv"
    if not path.exists():
        raise SystemExit(f"missing {path}; run with --write-demo first")
    draw(read_rows(path), args.out, args.width, args.height)


if __name__ == "__main__":
    main()
