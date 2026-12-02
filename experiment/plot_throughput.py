#!/usr/bin/env python3
"""Grouped strip plot for the SkyFlow vs. baselines throughput experiment.

Every bar is the mean of N runs, but each individual run is also drawn on top as
a jittered dot, so the run-to-run variance of an inter-cloud transfer stays
visible instead of being hidden behind a single mean. A standard-deviation (or
SEM / 95% CI) whisker sits on top of the bar and a short line marks the median.

Layout, as specified for the paper figures:

    X: 3 links (source region -> destination region, e.g. "asia-us west")
       x 2 object-storage pairs, packed next to each other. Both read from GCS
       (Google Cloud Storage); only the destination store changes:
           GCS->GCS    plain colour
           GCS->Vultr  diagonal hatching
       x 4 schemes (Skyplane / Rclone / GST / SkyFlow, told apart by colour)

The script is data-driven: point ``--data`` at a CSV produced by the harness.
``--write-demo`` emits a synthetic CSV with the same schema so the figure can be
laid out before the real measurements exist.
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
from matplotlib.patches import Patch

# Edit these three lists to change what the figure covers. Link names are used
# verbatim as the bottom row of labels, so keep them short and lower-case.
LINKS = ["asia-us west", "asia-europe", "europe-us west"]
# GCS = Google Cloud Storage, the official abbreviation for the GCP object
# store. Vultr Object Storage has no standard short form, so the vendor name is
# kept rather than borrowing "S3", which is an AWS product name.
SRC_PAIRS = ["GCS→GCS", "GCS→Vultr"]
SCHEMES = ["Skyplane", "Rclone", "GST", "SkyFlow"]

# Plain fill vs. diagonal hatching is what tells the two storage pairs apart.
SRC_PAIR_HATCH = {"GCS→GCS": None, "GCS→Vultr": "///"}

SCHEME_COLORS = {
    "Skyplane": "#4C72B0",
    "Rclone": "#DD8452",
    "GST": "#55A868",
    "SkyFlow": "#C44E52",
}

# Geometry. Bars stay narrow with a clear gutter between them, otherwise the
# dots inside merge into one blob and the bar looks like a single mean again.
BAR_W = 0.56
SCHEME_STEP = 0.80
SCHEME_SPAN = len(SCHEMES) * SCHEME_STEP
# The two cloud pairs sit close together: they answer the same link question,
# so a wide gap would read as four unrelated groups.
PAIR_GAP = 0.30
PAIR_SPAN = SCHEME_SPAN + PAIR_GAP
LINK_GAP = 1.00
LINK_SPAN = len(SRC_PAIRS) * PAIR_SPAN + LINK_GAP

# Synthetic data: (link, storage pair) -> scheme -> (mean, sd). Only used by
# --write-demo; the spreads are deliberately uneven so the overlay is visible.
DEMO_10G = {
    ("asia-us west", "GCS→GCS"): {"Skyplane": (620, 45), "Rclone": (300, 62), "GST": (545, 76), "SkyFlow": (785, 20)},
    ("asia-us west", "GCS→Vultr"): {"Skyplane": (500, 64), "Rclone": (240, 76), "GST": (410, 92), "SkyFlow": (675, 35)},
    ("asia-europe", "GCS→GCS"): {"Skyplane": (575, 40), "Rclone": (282, 55), "GST": (468, 66), "SkyFlow": (720, 24)},
    ("asia-europe", "GCS→Vultr"): {"Skyplane": (455, 68), "Rclone": (220, 72), "GST": (385, 86), "SkyFlow": (640, 31)},
    ("europe-us west", "GCS→GCS"): {"Skyplane": (540, 50), "Rclone": (262, 58), "GST": (442, 70), "SkyFlow": (695, 26)},
    ("europe-us west", "GCS→Vultr"): {"Skyplane": (430, 72), "Rclone": (205, 82), "GST": (360, 98), "SkyFlow": (612, 39)},
}

DEMO_100G = {
    ("asia-us west", "GCS→GCS"): {"Skyplane": (3.10, 0.22), "Rclone": (1.52, 0.30), "GST": (2.70, 0.39), "SkyFlow": (3.90, 0.10)},
    ("asia-us west", "GCS→Vultr"): {"Skyplane": (2.50, 0.31), "Rclone": (1.20, 0.37), "GST": (2.05, 0.45), "SkyFlow": (3.38, 0.17)},
    ("asia-europe", "GCS→GCS"): {"Skyplane": (2.88, 0.20), "Rclone": (1.41, 0.28), "GST": (2.34, 0.33), "SkyFlow": (3.60, 0.12)},
    ("asia-europe", "GCS→Vultr"): {"Skyplane": (2.28, 0.33), "Rclone": (1.10, 0.35), "GST": (1.92, 0.42), "SkyFlow": (3.20, 0.15)},
    ("europe-us west", "GCS→GCS"): {"Skyplane": (2.70, 0.26), "Rclone": (1.31, 0.29), "GST": (2.22, 0.36), "SkyFlow": (3.45, 0.14)},
    ("europe-us west", "GCS→Vultr"): {"Skyplane": (2.15, 0.35), "Rclone": (1.02, 0.40), "GST": (1.80, 0.48), "SkyFlow": (3.05, 0.19)},
}


def load_runs(path: Path) -> dict[tuple[str, str, str], list[float]]:
    """Read the long-format CSV: link,src_pair,scheme,run,value."""
    runs: dict[tuple[str, str, str], list[float]] = defaultdict(list)
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            key = (row["link"].strip(), row["src_pair"].strip(), row["scheme"].strip())
            runs[key].append(float(row["value"]))
    return runs


def write_demo(path: Path, scale: str, n_runs: int, seed: int) -> None:
    table = DEMO_10G if scale == "10g" else DEMO_100G
    rng = np.random.default_rng(seed)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["link", "src_pair", "scheme", "run", "value"])
        for link in LINKS:
            for pair in SRC_PAIRS:
                for scheme in SCHEMES:
                    mean, sd = table[(link, pair)][scheme]
                    for run in range(1, n_runs + 1):
                        value = max(0.01, float(rng.normal(mean, sd)))
                        writer.writerow([link, pair, scheme, run, f"{value:.3f}"])
    print(f"wrote demo data -> {path} ({len(LINKS) * len(SRC_PAIRS) * len(SCHEMES) * n_runs} rows)")


def bar_center(link_idx: int, pair_idx: int, scheme_idx: int) -> float:
    link_off = link_idx * LINK_SPAN
    pair_off = link_off + pair_idx * PAIR_SPAN
    return pair_off + scheme_idx * SCHEME_STEP + BAR_W / 2


def error_value(values: list[float], mode: str) -> float:
    n = len(values)
    if n < 2:
        return 0.0
    sd = float(np.std(values, ddof=1))
    if mode == "sd":
        return sd
    if mode == "sem":
        return sd / np.sqrt(n)
    return 1.96 * sd / np.sqrt(n)  # 95% CI of the mean


def plot(runs: dict[tuple[str, str, str], list[float]], args: argparse.Namespace) -> None:
    plt.rcParams["hatch.linewidth"] = 0.9
    fig, ax = plt.subplots(figsize=(11.0, 4.6))
    rng = np.random.default_rng(args.seed)

    peak = 0.0
    for li, link in enumerate(LINKS):
        for pi, pair in enumerate(SRC_PAIRS):
            for k, scheme in enumerate(SCHEMES):
                values = runs.get((link, pair, scheme))
                if not values:
                    continue
                peak = max(peak, max(values))
                x = bar_center(li, pi, k)
                mean = float(np.mean(values))
                err = error_value(values, args.err)

                ax.bar(
                    x, mean, width=BAR_W, color=SCHEME_COLORS[scheme], alpha=0.66,
                    edgecolor="black", linewidth=0.6,
                    hatch=SRC_PAIR_HATCH[pair], zorder=2,
                )
                ax.errorbar(
                    x, mean, yerr=err, fmt="none", ecolor="#222222",
                    elinewidth=0.9, capsize=3.0, capthick=0.9, zorder=4,
                )
                # Median marker: mean alone hides a skewed tail.
                median = float(np.median(values))
                ax.hlines(
                    median, x - BAR_W * 0.32, x + BAR_W * 0.32,
                    color="white", lw=1.5, zorder=5,
                )
                jitter = rng.uniform(-BAR_W * 0.22, BAR_W * 0.22, len(values))
                ax.scatter(
                    np.full(len(values), x) + jitter, values, s=20,
                    color="#111111", alpha=0.85, linewidths=0, zorder=6,
                )

    # Two-line x axis: cloud pair close to the axis, link name below.
    transform = ax.get_xaxis_transform()
    pair_span_visual = (len(SCHEMES) - 1) * SCHEME_STEP + BAR_W
    for li, link in enumerate(LINKS):
        for pi, pair in enumerate(SRC_PAIRS):
            center = li * LINK_SPAN + pi * PAIR_SPAN + pair_span_visual / 2
            ax.text(center, -0.055, pair, ha="center", va="top", fontsize=8.5,
                    color="#333333", transform=transform)
        link_center = li * LINK_SPAN + (PAIR_SPAN + pair_span_visual) / 2
        ax.text(link_center, -0.150, link, ha="center", va="top", fontsize=10.5,
                fontweight="bold", transform=transform)

    ax.set_xticks([])
    ax.set_xlim(-0.6, len(LINKS) * LINK_SPAN - LINK_GAP + 0.6)
    ax.set_ylim(0, peak * 1.22 if peak else 1.0)
    ax.set_ylabel(args.ylabel, fontsize=10)
    ax.yaxis.grid(True, ls=":", lw=0.6, color="#bbbbbb", zorder=1)
    ax.set_axisbelow(True)
    for side in ("top", "right"):
        ax.spines[side].set_visible(False)

    handles = [
        Patch(facecolor=SCHEME_COLORS[s], alpha=0.66, edgecolor="black", label=s) for s in SCHEMES
    ] + [
        Patch(facecolor="#BBBBBB", edgecolor="black", hatch=SRC_PAIR_HATCH[p], label=p)
        for p in SRC_PAIRS
    ]
    ax.legend(
        handles=handles, loc="lower center", bbox_to_anchor=(0.5, 1.0), ncol=6,
        frameon=False, fontsize=8.5, handlelength=1.2, columnspacing=1.1,
        title=f"bar = mean · dots = individual runs (n={args.note}) · whisker = {args.err.upper()}",
        title_fontsize=8.0,
    )
    if args.title:
        ax.set_title(args.title, fontsize=11, pad=36)

    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    for ext in ("png", "pdf"):
        target = out.with_suffix("." + ext)
        fig.savefig(target, dpi=args.dpi, bbox_inches="tight")
        print(f"wrote {target}")
    plt.close(fig)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--data", type=Path, help="long-format CSV: link,src_pair,scheme,run,value")
    parser.add_argument("--out", default="output/figure", help="output path without extension")
    parser.add_argument("--err", choices=["sd", "sem", "ci"], default="sd", help="whisker meaning")
    parser.add_argument("--ylabel", default="Throughput (Mbps)")
    parser.add_argument("--title", default="")
    parser.add_argument("--note", default="5", help="run count shown in the legend")
    parser.add_argument("--seed", type=int, default=7, help="jitter seed; fixed so figures are reproducible")
    parser.add_argument("--dpi", type=int, default=300)
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    parser.add_argument("--demo-scale", choices=["10g", "100g"], default="10g")
    parser.add_argument("--demo-runs", type=int, default=5)
    args = parser.parse_args()

    if args.write_demo:
        write_demo(args.write_demo, args.demo_scale, args.demo_runs, args.seed)
        return

    if not args.data:
        parser.error("--data is required unless --write-demo is used")
    runs = load_runs(args.data)
    if not runs:
        parser.error(f"no rows parsed from {args.data}")
    plot(runs, args)


if __name__ == "__main__":
    main()
