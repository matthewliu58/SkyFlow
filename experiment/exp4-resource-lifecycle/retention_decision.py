#!/usr/bin/env python3
"""Fig. 1 and Fig. 2 - retention decisions from real burst cases.

Fig. 1 (burst-cases): a histogram of burst gaps from a real trace, coloured by which
policy can keep a VM across each gap. Dark bars are covered by both fixed T0 and
adaptive r(t); light bars are covered only by adaptive; grey bars are covered by
neither. A single burst is one run of consecutive triggers; the gap to the next run
is what retention must bridge.

Fig. 2 (param-cost): what each core knob costs. The two parameters that actually move
the bill are swept one at a time, the other held at its default: T0 (the window every
idle gap keeps open) and lambda (the extra window recent burstiness buys). Both are
read on one USD axis, so the steeper curve is visibly the expensive way to buy
coverage. What that money buys is Fig. 1 (coverage) and Fig. 3 (react latency).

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
    # Bins are offset by 20 s and 80 s wide so that both limits (180 s and 420 s) land
    # exactly on a bin edge. Otherwise one bar straddles a threshold and has to be
    # coloured for a range it only half occupies, contradicting the line it crosses.
    bins = np.arange(20, 1260, 80)
    counts, edges = np.histogram(intervals, bins=bins)

    # Two categorical accents plus a neutral: what both policies cover (blue), the
    # middle band only adaptive reaches (orange - the band the figure is about), and
    # the long gaps nobody can shield (neutral grey).
    bar_both, bar_adaptive, bar_neither = fs.DORMANT, "#DD8452", "#D9D9D9"
    bar_colors = []
    for left, right in zip(edges[:-1], edges[1:]):
        mid = (left + right) / 2
        if mid <= fixed_limit:
            bar_colors.append(bar_both)
        elif mid <= adaptive_limit:
            bar_colors.append(bar_adaptive)
        else:
            bar_colors.append(bar_neither)
    ax.bar(edges[:-1], counts, width=(edges[1] - edges[0]) * 0.96,
           color=bar_colors, edgecolor="white", linewidth=0.8, align="edge", zorder=2)

    # Darker crimson than the orange bars so the threshold stays readable where it
    # cuts through them; the adaptive threshold is black.
    fixed_line = "#A83236"
    ax.axvline(fixed_limit, color=fixed_line, lw=1.4, ls="--", zorder=3)
    ax.axvline(adaptive_limit, color=fs.INK, lw=1.4, ls="--", zorder=3)

    fixed_cov = sum(v <= fixed_limit for v in intervals) / len(intervals) * 100
    adaptive_cov = sum(v <= adaptive_limit for v in intervals) / len(intervals) * 100
    box = dict(boxstyle="round,pad=0.25", facecolor="white", edgecolor=fs.GRID, lw=0.7)
    # Each label sits up and to the right of its line and points back at it, so a
    # percentage can never be read against the wrong threshold. x is in data units and
    # y in axes fraction, so a label keeps its height whatever the counts do.
    for limit, label, color in (
        (fixed_limit, f"fixed {fixed_cov:.0f}%", fixed_line),
        (adaptive_limit, f"adaptive {adaptive_cov:.0f}%", fs.INK),
    ):
        ax.annotate(label, xy=(limit, 0.78), xycoords=ax.get_xaxis_transform(),
                    xytext=(limit + 52, 0.96), textcoords=ax.get_xaxis_transform(),
                    ha="left", va="top", fontsize=8.6, color=color, bbox=box, zorder=4,
                    arrowprops=dict(arrowstyle="-|>", mutation_scale=9, color=color,
                                    lw=0.9, shrinkA=2, shrinkB=1))

    from matplotlib.patches import Patch
    handles = [
        Patch(facecolor=bar_both, edgecolor="white", lw=0.8, label="Both"),
        Patch(facecolor=bar_adaptive, edgecolor="white", lw=0.8, label="Adaptive only"),
        Patch(facecolor=bar_neither, edgecolor=fs.GRID, lw=0.6, label="Neither"),
    ]
    ax.legend(handles=handles, loc="upper right", fontsize=8.6, handlelength=1.4,
              borderpad=0.3, frameon=True)

    # The configuration behind the two thresholds, stated in the figure: without it
    # the percentages are unreadable (43% of what setting?). Values come from the same
    # constants the thresholds are drawn from, so they cannot drift apart.
    ax.text(0.40, 0.70, f"fixed: T0 = {fixed_limit:.0f} s",
            transform=ax.transAxes, fontsize=8.6, color=fixed_line,
            ha="left", va="top", zorder=4)
    ax.text(0.40, 0.62,
            "adaptive: T0 = {:.0f} s, λ = {:.0f} s, τ = {:.0f} s".format(
                fixed_limit, demo_data.RET_LAMBDA, demo_data.RET_TAU),
            transform=ax.transAxes, fontsize=8.6, color=fs.INK,
            ha="left", va="top", zorder=4)

    ax.set_xlabel("Time between consecutive spikes (s)", fontsize=11)
    ax.set_ylabel("Count", fontsize=11)
    ax.set_xticks([0, 400, 800, 1200])
    ax.tick_params(labelsize=10)
    ax.grid(axis="y", zorder=0)
    fig.subplots_adjust(left=0.11, right=0.97, bottom=0.14, top=0.95)
    fs.save(fig, out)


def draw_param_cost(rows: list[dict], out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    fs.full_frame(ax)

    # One curve per core parameter on a shared USD axis, so the slopes are comparable:
    # T0 is the brute-force knob (every idle gap pays), lambda is the activity-weighted
    # one (only bursty stretches pay). Each end point carries what the money bought, so a
    # steeper curve can never be read as "more expensive" without its coverage next to it.
    series = {
        "T0": dict(color=fs.INK, marker="o", label="T0 - fixed window (λ = 0)"),
        "lambda": dict(color=fs.DORMANT, marker="s", label="λ - activity weight (T0 = 3 min)"),
    }
    for key, style in series.items():
        pts = sorted((r for r in rows if r["param"] == key),
                     key=lambda r: float(r["value_min"]))
        x = [float(r["value_min"]) for r in pts]
        y = [float(r["cost_usd"]) for r in pts]
        ax.plot(x, y, lw=1.6, ms=5.5, mec="white", mew=0.9, zorder=3, **style)
        ax.annotate(f"{y[-1]:.1f} · {float(pts[-1]['warm_hit_rate']) * 100:.0f}% warm",
                    (x[-1], y[-1]), textcoords="offset points",
                    xytext=(8, 0), va="center", fontsize=8.2, color=style["color"])

    ax.set_xlabel("Core parameter value (min)", fontsize=11)
    ax.set_ylabel("Cost over one trace window (USD)", fontsize=11)
    ax.set_xlim(-0.4, 13.2)
    ax.set_xticks([0, 2, 4, 6, 8, 10])
    ax.set_ylim(0, 58)
    ax.tick_params(labelsize=10)
    ax.grid(axis="y", zorder=0)
    ax.legend(loc="upper left", fontsize=8.6, borderpad=0.3, labelspacing=0.4,
              handlelength=2.0)

    # The constants and the label convention belong inside the panel, in the empty
    # lower-right corner, so the figure is readable without a caption underneath.
    ax.text(0.97, 0.04,
            "end labels: cost · warm-hit rate\n"
            "one knob at a time; tau = 200 s, T_theta = 20 min",
            transform=ax.transAxes, ha="right", va="bottom",
            fontsize=8, color=fs.MUTED, linespacing=1.6, zorder=4)

    fig.subplots_adjust(left=0.13, right=0.97, bottom=0.13, top=0.96)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out-burst", default="output/fig1-burst-cases")
    parser.add_argument("--out-param", default="output/fig2-param-cost")
    parser.add_argument("--write-demo", action="store_true")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)
    cases = read_csv(data_dir / "burst-cases.csv")
    costs = read_csv(data_dir / "param-cost.csv")
    draw_burst_cases(cases, args.out_burst, args.width, args.height)
    draw_param_cost(costs, args.out_param, args.width, args.height)


if __name__ == "__main__":
    main()
