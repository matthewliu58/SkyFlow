#!/usr/bin/env python3
"""Fig. 2 - where the react latency goes, cold start vs dormant reuse.

Horizontal stacked bars, one row per strategy and percentile. The four phases are
request resources -> prepare environment (copy files) -> compute route (Envoy
registration) -> usable. A started VM can serve immediately, so there is no separate
"start" phase. Dormant reuse still requests, routes and serves; what it skips is
copying files into a fresh VM, so the cold start turns into a wake-up.

    python react_breakdown.py --write-demo
    python react_breakdown.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import matplotlib.pyplot as plt
import numpy as np

import demo_data
import figure_style as fs

STRATEGIES = ("Cold start", "Dormant reuse")
ROW_LABELS = ("P50", "P95")
MIN_LABEL_WIDTH = 17.0  # seconds; narrower segments get no inline text
# Four phases: request -> prepare -> route -> usable.
PHASE_LABELS = {
    "request": "Request VM",
    "prepare": "Prepare env",
    "route": "Compute route",
    "usable": "Usable",
}


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def phase_table(rows: list[dict], strategy: str) -> dict[str, float]:
    """P50 and P95 of each phase for one strategy."""
    subset = [r for r in rows if r["strategy"] == strategy]
    table = {}
    for q in ROW_LABELS:
        pivot = 50 if q == "P50" else 95
        table[q] = {p: float(np.percentile([float(r[f"{p}_s"]) for r in subset], pivot))
                    for p in fs.PHASES}
    return table


def draw(rows, out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    # y positions: cold P50, cold P95, dormant P50, dormant P95 (top to bottom).
    ys = [3.0, 2.3, 1.2, 0.5]
    bar_h = 0.52
    totals: dict[tuple[str, str], float] = {}

    table = {s: phase_table(rows, s) for s in STRATEGIES}

    for strategy, base_y in ((STRATEGIES[0], 3.0), (STRATEGIES[1], 1.2)):
        for i, q in enumerate(ROW_LABELS):
            y = base_y - i * 0.7
            left = 0.0
            values = table[strategy][q]
            alpha = 1.0 if q == "P50" else 0.42
            for phase in fs.PHASES:
                v = values[phase]
                if v <= 0:
                    continue
                ax.barh(y, v, left=left, height=bar_h, color=fs.PHASE_COLORS[phase],
                        alpha=alpha, edgecolor="white", linewidth=0.8, zorder=2)
                if v >= MIN_LABEL_WIDTH:
                    txt = "white" if q == "P50" else fs.INK
                    ax.text(left + v / 2, y, f"{v:.0f}", ha="center", va="center",
                            fontsize=8.4, color=txt, zorder=3)
                left += v
            totals[(strategy, q)] = left
            ax.text(left + 4, y, f"{left:.0f} s", ha="left", va="center",
                    fontsize=9.2, fontweight="bold", color=fs.INK)

    # Dormant reuse never copies files into a fresh VM; mark the skipped phase once.
    skip_x = table[STRATEGIES[1]]["P50"]["request"]
    ax.text(skip_x + 2, 1.62, "prepare env skipped (VM already warm)",
            ha="left", va="center", fontsize=7.8, color=fs.MUTED, style="italic")

    ax.set_yticks(ys)
    ax.set_yticklabels(("Cold start\nP50", "Cold start\nP95",
                        "Dormant reuse\nP50", "Dormant reuse\nP95"), fontsize=9.6)
    ax.set_ylim(0.1, 3.45)
    ax.set_xlim(0, max(totals.values()) * 1.14)
    ax.set_xlabel("Latency contribution (s)")
    ax.grid(axis="x", zorder=0)

    handles = [plt.Rectangle((0, 0), 1, 1, facecolor=fs.PHASE_COLORS[p]) for p in fs.PHASES]
    ax.legend(handles, [PHASE_LABELS[p] for p in fs.PHASES],
              loc="lower left", bbox_to_anchor=(-0.02, 1.005), ncol=4,
              fontsize=8.6, handlelength=1.4, columnspacing=1.1, borderpad=0.3, frameon=False)

    fig.subplots_adjust(left=0.225, right=0.965, bottom=0.125, top=0.875)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/fig3-react-breakdown")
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
