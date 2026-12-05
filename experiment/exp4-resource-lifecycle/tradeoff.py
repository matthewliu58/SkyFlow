#!/usr/bin/env python3
"""Fig. 4 - the latency/cost trajectory of the retention sweep.

Each dot is one full experiment at a fixed T0; the line simply joins them in parameter
order, so every position on the curve can be traced back to a setting. Fast lives on
the left, cheap lives at the bottom, so the interesting part is the shape: near the top
of the sweep the curve flattens - more money stops buying any speed. The static
over-provision point is the reference for "fastest, at what price".

No optimum is marked on purpose: the figure shows the trade-off, the reader picks.

    python tradeoff.py --write-demo
    python tradeoff.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import matplotlib.pyplot as plt

import demo_data
import figure_style as fs

SWEEP = "SkyFlow"
STATIC = "Static over-provision"

# Label offsets in points, one per T0 in sweep order. All labels sit above-right of
# their dot: the curve descends to the right, so that quadrant is always empty.
LABEL_OFFSETS = ((7, 7), (-2, 9), (7, 7), (7, 7), (7, 7), (8, 6), (8, 6))


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def draw(rows, out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    sweep = sorted((r for r in rows if r["strategy"] == SWEEP), key=lambda r: float(r["t0_min"]))
    statics = [r for r in rows if r["strategy"] == STATIC]

    xs = [float(r["latency_p50_s"]) for r in sweep]
    ys = [float(r["cost_usd"]) for r in sweep]

    ax.plot(xs, ys, color=fs.INK, lw=1.1, ls=(0, (5, 2.4)), zorder=2)
    ax.scatter(xs, ys, s=62, color=fs.SWEEP, edgecolors="white", linewidths=0.9, zorder=3)

    for i, (r, x, y) in enumerate(zip(sweep, xs, ys)):
        dx, dy = LABEL_OFFSETS[i % len(LABEL_OFFSETS)]
        ax.annotate(f"T0={r['t0_min']}", (x, y), textcoords="offset points", xytext=(dx, dy),
                    fontsize=8.4, color=fs.INK,
                    ha="left" if dx > 0 else "right", va="bottom" if dy > 0 else "top")

    for r in statics:
        sx, sy = float(r["latency_p50_s"]), float(r["cost_usd"])
        ax.scatter([sx], [sy], s=210, marker="*", color=fs.STATIC,
                   edgecolors="white", linewidths=1.0, zorder=4)
        ax.annotate("static over-provision", (sx, sy), textcoords="offset points",
                    xytext=(10, -6), ha="left", va="top", fontsize=8.6, color=fs.INK)

    ax.set_xlabel("React latency, P50 (s)")
    ax.set_ylabel("Total cost (USD)")
    ax.set_xlim(min(xs) - 12, max(xs) + 22)
    ax.set_ylim(min(ys) - 3, max(list(ys) + [float(r["cost_usd"]) for r in statics]) + 6)
    ax.grid(True, zorder=0)

    handles = [
        plt.Line2D([], [], color=fs.SWEEP, marker="o", ls="none", markersize=7,
                   markeredgecolor="white", label=f"{SWEEP}: T0 sweep"),
        plt.Line2D([], [], color=fs.STATIC, marker="*", ls="none", markersize=12,
                   markeredgecolor="white", label=STATIC),
    ]
    ax.legend(handles=handles, loc="upper right", fontsize=8.8, handlelength=1.2,
              borderpad=0.5, labelspacing=0.5)

    fig.subplots_adjust(left=0.125, right=0.972, bottom=0.135, top=0.955)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/fig4-latency-cost-tradeoff")
    parser.add_argument("--write-demo", action="store_true")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)
    path = data_dir / "retention-sweep.csv"
    if not path.exists():
        raise SystemExit(f"missing {path}; run with --write-demo first")

    draw(read_rows(path), args.out, args.width, args.height)


if __name__ == "__main__":
    main()
