#!/usr/bin/env python3
"""Fig. 1 and Fig. 2 - retention decisions from real burst cases.

Fig. 1 (burst-cases): a histogram of burst gaps from a real trace, coloured by which
policy can keep a VM across each gap. Dark bars are covered by both fixed T0 and
adaptive r(t); light bars are covered only by adaptive; grey bars are covered by
neither. A single burst is one run of consecutive triggers; the gap to the next run
is what retention must bridge.

Fig. 2 (t0-selection): the cost of that coverage. Sweeping T0 trades react latency
against idle cost. The flat region is where a reasonable T0 is chosen from the
observed cases, not a marked "optimum".

    python retention_decision.py --write-demo
    python retention_decision.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import numpy as np
import matplotlib.pyplot as plt

import demo_data
import figure_style as fs


def read_csv(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def draw_burst_cases(cases: list[dict], out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    fixed_limit = demo_data.RET_T0
    adaptive_limit = demo_data.RET_T0 + demo_data.RET_LAMBDA
    intervals = [float(r["interval_s"]) for r in cases]
    bins = np.arange(0, 1260, 80)
    counts, edges = np.histogram(intervals, bins=bins)

    # Grey ramp per coverage class: fixed T0 covers the short gaps, adaptive r(t)
    # also covers the middle band, neither covers a long idle period. Keeping the
    # bars grey leaves the two threshold lines (red, black) as the only accents.
    grey_both, grey_adaptive = "#585858", "#A6A6A6"
    bar_colors = []
    for left, right in zip(edges[:-1], edges[1:]):
        mid = (left + right) / 2
        if mid <= fixed_limit:
            bar_colors.append(grey_both)
        elif mid <= adaptive_limit:
            bar_colors.append(grey_adaptive)
        else:
            bar_colors.append(fs.SHADE)
    ax.bar(edges[:-1], counts, width=(edges[1] - edges[0]) * 0.96,
           color=bar_colors, edgecolor="white", linewidth=0.6, align="edge", zorder=2)

    ax.axvline(fixed_limit, color=fs.COLD, lw=1.4, ls="--", zorder=3)
    ax.axvline(adaptive_limit, color=fs.INK, lw=1.4, ls="--", zorder=3)

    fixed_cov = sum(v <= fixed_limit for v in intervals) / len(intervals) * 100
    adaptive_cov = sum(v <= adaptive_limit for v in intervals) / len(intervals) * 100
    box = dict(boxstyle="round,pad=0.25", facecolor="white", edgecolor=fs.GRID, lw=0.7)
    # y in axes fraction, x in data units so each label hugs the right side of its line.
    ax.text(fixed_limit + 14, 0.96, f"fixed {fixed_cov:.0f}%",
            transform=ax.get_xaxis_transform(), fontsize=8.6, color=fs.COLD,
            ha="left", va="top", bbox=box, zorder=4)
    ax.text(adaptive_limit + 14, 0.96, f"adaptive {adaptive_cov:.0f}%",
            transform=ax.get_xaxis_transform(), fontsize=8.6, color=fs.INK,
            ha="left", va="top", bbox=box, zorder=4)

    from matplotlib.patches import Patch
    handles = [
        Patch(facecolor=grey_both, label="Both"),
        Patch(facecolor=grey_adaptive, label="Adaptive only"),
        Patch(facecolor=fs.SHADE, edgecolor=fs.GRID, label="Neither"),
    ]
    ax.legend(handles=handles, loc="upper right", fontsize=8.6, handlelength=1.4,
              borderpad=0.3, frameon=True)

    ax.set_xlabel("Time between consecutive spikes (s)", fontsize=11)
    ax.set_ylabel("Count", fontsize=11)
    ax.set_xticks([0, 400, 800, 1200])
    ax.tick_params(labelsize=10)
    ax.grid(axis="y", zorder=0)
    fig.subplots_adjust(left=0.11, right=0.97, bottom=0.14, top=0.95)
    fs.save(fig, out)


def draw_t0_selection(sweep: list[dict], out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    t0 = [r for r in sweep if r["param"] == "T0"]
    xs = [float(r["value"]) / 60 for r in t0]  # minutes
    lat = [float(r["latency_p50_s"]) for r in t0]
    cost = [float(r["cost_usd"]) for r in t0]
    ax.plot(xs, lat, color=fs.INK, lw=1.8, marker="o", ms=5.5, zorder=3)
    ax.set_xlabel("T0 (min)", fontsize=11)
    ax.set_ylabel("React latency P50 (s)", fontsize=11, color=fs.INK)
    ax.tick_params(axis="y", labelcolor=fs.INK, labelsize=10)
    ax.tick_params(axis="x", labelsize=10)
    ax.grid(True, zorder=0)

    ax2 = ax.twinx()
    ax2.plot(xs, cost, color=fs.COLD, lw=1.6, ls="--", marker="s", ms=5.0, zorder=3)
    ax2.set_ylabel("Idle cost (USD)", fontsize=11, color=fs.COLD)
    ax2.tick_params(axis="y", labelcolor=fs.COLD, labelsize=10)
    for side in ("top", "right", "bottom", "left"):
        ax2.spines[side].set_visible(False)

    knee_lo, knee_hi = 5.0, 10.0
    ax.axvspan(knee_lo, knee_hi, color=fs.DORMANT, alpha=0.08, lw=0, zorder=0)
    ax.text((knee_lo + knee_hi) / 2, ax.get_ylim()[1] * 0.94, "reasonable range",
            ha="center", fontsize=8.6, color=fs.DORMANT, fontweight="bold")
    handles = [
        plt.Line2D([], [], color=fs.INK, marker="o", ls="-", lw=1.8,
                   markersize=6, label="Latency P50"),
        plt.Line2D([], [], color=fs.COLD, marker="s", ls="--", lw=1.6,
                   markersize=5, label="Idle cost"),
    ]
    ax.legend(handles=handles, loc="center right", fontsize=8.4, handlelength=1.4,
              borderpad=0.35)
    fig.subplots_adjust(left=0.13, right=0.88, bottom=0.14, top=0.95)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out-burst", default="output/fig1-burst-cases")
    parser.add_argument("--out-t0", default="output/fig2-t0-selection")
    parser.add_argument("--write-demo", action="store_true")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)
    cases = read_csv(data_dir / "burst-cases.csv")
    sweep = read_csv(data_dir / "param-sweep.csv")
    draw_burst_cases(cases, args.out_burst, args.width, args.height)
    draw_t0_selection(sweep, args.out_t0, args.width, args.height)


if __name__ == "__main__":
    main()
