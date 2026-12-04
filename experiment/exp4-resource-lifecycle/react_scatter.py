#!/usr/bin/env python3
"""Fig. 3 - the react latency of every burst, not just the average.

One dot per burst, so the reader can see (and check) that the gap between the two
strategies is not produced by a single lucky run. The median is a solid rule, P95 a
dashed one; the ratio of both is printed in the corner.

    python react_scatter.py --write-demo
    python react_scatter.py
"""

from __future__ import annotations

import argparse
import csv
import random
from pathlib import Path

import matplotlib.pyplot as plt
import numpy as np

import demo_data
import figure_style as fs

STRATEGIES = ("Cold start", "Dormant reuse")
COLORS = {"Cold start": fs.COLD, "Dormant reuse": fs.DORMANT}


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def total_latency(row: dict) -> float:
    return sum(float(row[f"{p}_s"]) for p in fs.PHASES)


def draw(rows, out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    rng = random.Random(3)
    stats = {}
    xticks = {"Cold start": 0.0, "Dormant reuse": 1.0}

    for strategy in STRATEGIES:
        values = np.array([total_latency(r) for r in rows if r["strategy"] == strategy])
        x0 = xticks[strategy]
        xs = [x0 + rng.uniform(-0.13, 0.13) for _ in values]
        ax.scatter(xs, values, s=40, color=COLORS[strategy], alpha=0.80,
                   edgecolors="white", linewidths=0.5, zorder=3)

        p50, p95 = float(np.percentile(values, 50)), float(np.percentile(values, 95))
        stats[strategy] = (p50, p95, len(values))
        ax.plot([x0 - 0.30, x0 + 0.30], [p50, p50], color=fs.INK, lw=1.7, zorder=4)
        ax.plot([x0 - 0.30, x0 + 0.30], [p95, p95], color=fs.INK, lw=1.1, ls=(0, (4, 2.4)), zorder=4)
        ax.text(x0 + 0.34, p50, f"P50 {p50:.0f}", ha="left", va="center", fontsize=8.6, color=fs.INK)
        ax.text(x0 + 0.34, p95, f"P95 {p95:.0f}", ha="left", va="center", fontsize=8.6, color=fs.MUTED)

    ratio50 = stats["Cold start"][0] / stats["Dormant reuse"][0]
    ratio95 = stats["Cold start"][1] / stats["Dormant reuse"][1]
    ax.text(0.02, 0.97, f"P50 ×{ratio50:.1f}   P95 ×{ratio95:.1f}", transform=ax.transAxes,
            ha="left", va="top", fontsize=9.6, fontweight="bold", color=fs.INK,
            bbox=dict(boxstyle="round,pad=0.34", facecolor="white", edgecolor=fs.GRID, lw=0.7))

    ax.set_xticks([xticks[s] for s in STRATEGIES])
    ax.set_xticklabels([f"{s}\n(n={stats[s][2]})" for s in STRATEGIES])
    ax.set_xlim(-0.55, 1.62)
    ax.set_ylim(0, max(stats[s][1] for s in STRATEGIES) * 1.24)
    ax.set_ylabel("End-to-end react latency (s)")
    ax.grid(axis="y", zorder=0)

    handles = [
        plt.Line2D([], [], color=fs.INK, lw=1.7, label="median"),
        plt.Line2D([], [], color=fs.INK, lw=1.1, ls=(0, (4, 2.4)), label="P95"),
        plt.Line2D([], [], color=fs.MUTED, marker="o", ls="none", markersize=6,
                   label="one burst"),
    ]
    ax.legend(handles=handles, loc="upper right", fontsize=8.2, handlelength=1.6,
              borderpad=0.5, labelspacing=0.45)

    fig.subplots_adjust(left=0.135, right=0.975, bottom=0.135, top=0.955)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/react-distribution")
    parser.add_argument("--write-demo", action="store_true")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)
    path = data_dir / "react-runs.csv"
    if not path.exists():
        raise SystemExit(f"missing {path}; run with --write-demo first")

    draw(read_rows(path), args.out, args.width, args.height)


if __name__ == "__main__":
    main()
