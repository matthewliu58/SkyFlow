"""Figure 3: SkyFlow's fairness and throughput move together.

X is the experiment timeline. The background bands are the input-load tiers
(30% -> 50% -> 70% -> 90% of the offered load), separated by dashed vertical
lines. Left axis: Jain index. Right axis: aggregate throughput.

Only SkyFlow is drawn here: the figure is not a comparison, it shows that this
one configuration's two curves rise and settle together as the load grows, i.e.
that its fairness is not bought with throughput. How the baselines behave under
the same ramp is argued in the text instead of being drawn twice.

SkyFlow gets two curves: Jain as a solid line with circle markers, throughput as
a dashed line with square markers. With one scheme on the page, colour no longer
encodes a configuration, so it encodes the quantity instead and each curve is
matched to its own axis label.

Data: long CSV with ``scheme,tier,time_s,jain,throughput_gbps``.

Run:
    python fairness_throughput.py --write-demo data/fairness-throughput.csv
    python fairness_throughput.py --data data/fairness-throughput.csv
"""

from __future__ import annotations

import argparse
import csv
from collections import defaultdict
from pathlib import Path

import matplotlib

matplotlib.use("Agg")

import matplotlib.pyplot as plt
import numpy as np
from matplotlib.transforms import blended_transform_factory

from figure_style import (
    BAND,
    DIVIDER,
    INK,
    MUTED,
    apply_style,
    full_frame,
    save,
)

# Only SkyFlow: the figure answers one question (does its fairness hold as the
# load grows), so a baseline series would only invite a comparison the caption
# does not make.
SCHEMES = ["SkyFlow"]

# Colour encodes the quantity, not a configuration: with a single scheme on the
# page, one red curve and one black curve are what keeps the two axes apart. Red
# is SkyFlow's own palette colour; black keeps the throughput curve at text ink.
JAIN_COLOR = "#C44E52"
THROUGHPUT_COLOR = INK

TIERS = [30, 50, 70, 90]

# Per-tier targets used by --write-demo: (Jain, aggregate throughput in Gbps).
# SkyFlow's Jain keeps climbing with the load; Throughput-Optimal's peaks in the
# middle tier and then falls away while its throughput keeps rising.
DEMO = {
    "Throughput-Optimal": {
        "jain": [0.958, 0.949, 0.905, 0.812],
        "thr": [1.35, 2.55, 3.60, 3.82],
    },
    "SkyFlow": {
        "jain": [0.940, 0.972, 0.981, 0.984],
        "thr": [1.05, 1.95, 2.92, 3.48],
    },
}


def load_series(path: Path) -> dict[str, list[tuple[float, float, float, float]]]:
    """Read the long CSV into scheme -> [(time, tier, jain, throughput)], time-sorted."""
    series: dict[str, list[tuple[float, float, float, float]]] = defaultdict(list)
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            series[row["scheme"].strip()].append(
                (
                    float(row["time_s"]),
                    float(row["tier"]),
                    float(row["jain"]),
                    float(row["throughput_gbps"]),
                )
            )
    for rows in series.values():
        rows.sort()
    return series


def write_demo(path: Path, tier_seconds: int, sample_interval: int, seed: int) -> None:
    rng = np.random.default_rng(seed)
    per_tier = max(2, tier_seconds // sample_interval)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["scheme", "tier", "time_s", "jain", "throughput_gbps"])
        for scheme in SCHEMES:
            jain_targets = DEMO[scheme]["jain"]
            thr_targets = DEMO[scheme]["thr"]
            time = 0.0
            prev_jain, prev_thr = jain_targets[0], thr_targets[0]
            for tier, jain, thr in zip(TIERS, jain_targets, thr_targets):
                # Each tier ramps from the previous tier's level to its own, so
                # the curve shows how fast the controllers settle, not a step.
                for k in range(per_tier):
                    frac = k / (per_tier - 1)
                    j = prev_jain + (jain - prev_jain) * frac + rng.normal(0, 0.004)
                    g = prev_thr + (thr - prev_thr) * frac + rng.normal(0, 0.05)
                    writer.writerow(
                        [scheme, tier, f"{time:.1f}", f"{min(1.0, max(0.0, j)):.4f}", f"{max(0.0, g):.3f}"]
                    )
                    time += sample_interval
                prev_jain, prev_thr = jain, thr
    rows = len(SCHEMES) * len(TIERS) * per_tier
    print(f"wrote demo data -> {path} ({rows} rows, {per_tier} samples per tier)")


def draw(series: dict[str, list[tuple[float, float, float, float]]], out: str, tier_seconds: int, jain_lim: tuple[float, float] | None, width: float, height: float) -> None:
    apply_style()
    # Landscape canvas like the other exp2 figures; fixed margins instead of a
    # tight crop keep the page exactly width x height.
    fig, ax = plt.subplots(figsize=(width, height))
    ax2 = ax.twinx()

    # Tier bands come first so every curve sits on top of the shading. Only the
    # boundaries are drawn as lines; the alternating fill just groups the bands
    # without adding another line to read.
    tiers = sorted({tier for rows in series.values() for _, tier, _, _ in rows})
    band_transform = blended_transform_factory(ax.transData, ax.transAxes)
    for idx, tier in enumerate(tiers):
        times = [t for rows in series.values() for t, tier_of_row, _, _ in rows if tier_of_row == tier]
        if not times:
            continue
        left, right = min(times), max(times)
        ax.axvspan(left, right, color=BAND, alpha=1.0 if idx % 2 == 0 else 0.0, zorder=0)
        ax.text(
            (left + right) / 2, 1.015, f"{tier:g}%", transform=band_transform,
            ha="center", va="bottom", fontsize=10, color=MUTED,
        )

    handles = []
    for scheme in SCHEMES:
        rows = series.get(scheme)
        if not rows:
            continue
        times = [row[0] for row in rows]
        jain = [row[2] for row in rows]
        thr = [row[3] for row in rows]

        # Solid + circle for fairness, dashed + square for throughput: the two
        # quantities stay separable in grayscale, and the axis is named in the
        # legend instead of relying on the reader noticing which side is which.
        h_jain, = ax.plot(
            times, jain, color=JAIN_COLOR, linestyle="-", linewidth=1.35,
            marker="o", markersize=4.2, markerfacecolor=JAIN_COLOR,
            markeredgecolor="white", markeredgewidth=0.7, zorder=6,
            label="Jain fairness index (left)",
        )
        h_thr, = ax2.plot(
            times, thr, color=THROUGHPUT_COLOR, linestyle="--", linewidth=1.25,
            marker="s", markersize=3.9, markerfacecolor="white",
            markeredgecolor=THROUGHPUT_COLOR, markeredgewidth=0.9, zorder=5,
            label="Aggregate throughput (right)",
        )
        handles += [h_jain, h_thr]

    # Boundary lines last so they cross the shading but stay behind the curves.
    for prev_tier in tiers[:-1]:
        prev_times = [t for rows in series.values() for t, tier, _, _ in rows if tier == prev_tier]
        if prev_times:
            ax.axvline(max(prev_times), color=DIVIDER, linestyle=(0, (4, 3)), linewidth=0.9, zorder=2)

    if jain_lim:
        ax.set_ylim(*jain_lim)
    else:
        lowest = min((row[2] for rows in series.values() for row in rows), default=0.0)
        ax.set_ylim(max(0.0, lowest - 0.05), 1.005)
    ax2.set_ylim(0, max((row[3] for rows in series.values() for row in rows), default=1.0) * 1.15)

    ax.set_xlabel("Experiment timeline (s)")
    # Labels stay ink-black: only the curves carry the two colours, so the text
    # keeps the same weight and value as every other label on the page.
    ax.set_ylabel("Jain fairness index")
    ax2.set_ylabel("Aggregate throughput (Gbps)")
    ax.yaxis.grid(True)
    ax.set_axisbelow(True)
    full_frame(ax)
    ax2.spines["right"].set_linewidth(0.9)
    ax2.spines["right"].set_color(INK)

    # Two entries only, so the legend sits in the one empty corner (the bottom
    # band, under the rising throughput curve) instead of below the axes.
    ax.legend(
        handles=handles, loc="lower left", ncol=1, fontsize=10,
        borderaxespad=0.9, handlelength=2.2, labelspacing=0.6, borderpad=0.6,
    )
    # Fixed margins sized to the two rotated axis labels and the tick numbers, so
    # the timeline gets the rest of the (landscape) page.
    fig.subplots_adjust(left=0.145, right=0.875, bottom=0.135, top=0.925)
    save(fig, out, tight=False)
    print(
        f"caption hint: tiers switch every {tier_seconds} s · "
        f"Jain on the left axis, throughput on the right · "
        "SkyFlow's Jain spread across tiers stays narrow"
    )


def main() -> None:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--data", type=Path, help="CSV: scheme,tier,time_s,jain,throughput_gbps")
    parser.add_argument("--out", default="output/fairness-throughput", help="output path without extension")
    parser.add_argument("--tier-seconds", type=int, default=120, help="duration of one input-load tier in seconds")
    parser.add_argument("--sample-interval", type=int, default=10, help="seconds between plotted samples")
    parser.add_argument("--jain-lim", type=float, nargs=2, metavar=("LOW", "HIGH"), help="explicit left-axis limits")
    parser.add_argument("--width", type=float, default=6.4, help="canvas width in inches")
    parser.add_argument("--height", type=float, default=4.8, help="canvas height in inches")
    parser.add_argument("--seed", type=int, default=7, help="demo-data seed; fixed for reproducibility")
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    args = parser.parse_args()

    if args.write_demo:
        write_demo(args.write_demo, args.tier_seconds, args.sample_interval, args.seed)
        return
    if not args.data:
        parser.error("pass --data or --write-demo")

    series = load_series(args.data)
    if not series:
        parser.error(f"no rows parsed from {args.data}")
    jain_lim = tuple(args.jain_lim) if args.jain_lim else None
    draw(series, args.out, args.tier_seconds, jain_lim, args.width, args.height)


if __name__ == "__main__":
    main()
