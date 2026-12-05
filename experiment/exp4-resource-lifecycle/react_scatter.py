#!/usr/bin/env python3
"""Fig. 3 - warm-hit rate vs burst interval: fixed T0 vs adaptive r(t).

This is the KPI of Sec. 5.2.2 that the latency figures cannot show: how many scale-out
events the retention mechanism actually turns into cheap warm reuses. One synthetic
workload per point (20 bursts at a fixed inter-arrival interval); the warm-hit rate is
the fraction of bursts that find a still-retained VM.

    fixed      r = T0, the window is the same regardless of recent activity
    adaptive   r = T0 + lambda*xi(t), extended by recent bursts

The two converge at very short intervals (both always warm) and very long ones (both
always cold); adaptive wins in the middle, where recent activity keeps the window
open. A shaded band marks that interval range, and the operating point is labelled.

    python react_scatter.py --write-demo
    python react_scatter.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import matplotlib.pyplot as plt

import demo_data
import figure_style as fs

FIXED_S = demo_data.RET_T0
ADAPTIVE_S = demo_data.RET_T0 + demo_data.RET_LAMBDA


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def draw(rows: list[dict], out: str, width: float, height: float,
         fixed_limit: float, adaptive_limit: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    g = [float(r["interval_s"]) for r in rows]
    fixed = [float(r["fixed_rate"]) * 100 for r in rows]
    adaptive = [float(r["adaptive_rate"]) * 100 for r in rows]

    # Shade the interval band where adaptive still retains but fixed has expired:
    # this is the region the mechanism is designed to win.
    lo, hi = fixed_limit, adaptive_limit
    ax.axvspan(lo, hi, color=fs.DORMANT, alpha=0.10, lw=0, zorder=0)
    ax.text((lo + hi) / 2, 88, "adaptive wins", ha="center", va="top", fontsize=8.6,
            color=fs.DORMANT, fontweight="bold")

    ax.plot(g, fixed, color=fs.COLD, lw=1.8, marker="o", ms=5.5, zorder=3,
            label=f"Fixed  T0 = {fixed_limit:.0f} s")
    ax.plot(g, adaptive, color=fs.DORMANT, lw=1.8, marker="s", ms=5.5, zorder=3,
            label=f"Adaptive  r = T0 + λ·ξ   (max ≈ {adaptive_limit:.0f} s)")

    ax.axvline(fixed_limit, color=fs.COLD, lw=0.9, ls=":", zorder=2)
    ax.axvline(adaptive_limit, color=fs.DORMANT, lw=0.9, ls=":", zorder=2)

    # Call out the largest gap between the two curves.
    gaps = [(a - f, gi) for gi, f, a in zip(g, fixed, adaptive)]
    gap, gi = max(gaps)
    if gap > 1:
        ai = g.index(gi)
        ax.annotate(f"+{gap:.0f} pp at {gi:.0f}s", xy=(gi, adaptive[ai]),
                    xytext=(gi + 90, 62),
                    fontsize=8.6, color=fs.INK, ha="left",
                    bbox=dict(boxstyle="round,pad=0.2", facecolor="white",
                              edgecolor=fs.GRID, lw=0.7),
                    arrowprops=dict(arrowstyle="-|>", lw=0.8, color=fs.INK,
                                    shrinkA=3, shrinkB=3))

    ax.set_xlim(0, max(g) * 1.03)
    ax.set_ylim(0, 104)
    ax.set_xticks(g)
    ax.set_xlabel("Burst interval (s)")
    ax.set_ylabel("Warm-hit rate (%)")
    ax.grid(axis="y", zorder=0)
    ax.legend(loc="lower left", fontsize=8.4, handlelength=1.8, borderpad=0.5,
              labelspacing=0.5)

    fig.subplots_adjust(left=0.135, right=0.975, bottom=0.135, top=0.955)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/fig3-react-distribution")
    parser.add_argument("--write-demo", action="store_true")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)
    path = data_dir / "warm-hit.csv"
    if not path.exists():
        raise SystemExit(f"missing {path}; run with --write-demo first")

    rows = read_rows(path)
    fixed_limit = demo_data.RET_T0
    adaptive_limit = demo_data.RET_T0 + demo_data.RET_LAMBDA
    draw(rows, args.out, args.width, args.height, fixed_limit, adaptive_limit)


if __name__ == "__main__":
    main()
