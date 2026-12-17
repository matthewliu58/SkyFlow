"""Figure 2: is SkyFlow more stable, and is the difference the algorithm's?

One axes, two boxes per configuration:

* the solid box is the variance of the queue backlog, the effect being claimed —
  lower and tighter is better, so SkyFlow should move its whole box down and
  shrink it;
* the hatched box is the variance of the node bandwidth, the control. All three
  configurations run on the same machines, so their bandwidth variance should be
  indistinguishable. If it is, the difference in the solid boxes comes from
  routing and rate control rather than from a calmer network.

Both metrics are in the same unit (Gbps^2), so they share one vertical axis
instead of two panels; the pairing per configuration is the thing being read,
and splitting it across panels makes the reader compare across a gutter.

The three columns are SkyFlow and the two single-term ablations of the routing
weight ``W_e = w_R Q_e + V_R p_e``, so this figure reads as "the weight matters
for stability, not just for the cost" — the hatched control says the network
was the same in all three cases.

Sampling model, repeated in the caption: one run lasts ``--duration`` seconds,
queue lengths are sampled every ``--interval`` seconds, and every
``--window``-second block of samples yields one variance value. One run
therefore contributes ``duration / window`` samples per configuration, and the
figure pools ``--runs`` repetitions.

Data: long CSV with ``config,metric,value`` where ``metric`` is
``queue_variance`` or ``bandwidth_variance``.

Run:
    python stability.py --write-demo data/stability.csv
    python stability.py --data data/stability.csv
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
from matplotlib.colors import to_rgba
from matplotlib.patches import Patch

from figure_style import (
    BOX_ALPHA,
    CONFIGS,
    CONFIG_COLORS,
    INK,
    apply_style,
    full_frame,
    save,
)

# Median of the synthetic distribution per metric, in Gbps^2. The queue medians
# are deliberately far apart (the effect being claimed); the bandwidth medians
# are deliberately equal (the control that rules out the environment).
DEMO_MEDIAN = {
    "queue_variance": {
        "Throughput-Optimal": 0.46,
        "Cost-Optimal": 0.58,
        "SkyFlow": 0.055,
    },
    "bandwidth_variance": {
        "Throughput-Optimal": 0.92,
        "Cost-Optimal": 0.95,
        "SkyFlow": 0.90,
    },
}

# Log-normal spread per metric, so every box has a right tail like real
# second-order statistics do.
DEMO_SIGMA = {"queue_variance": 0.40, "bandwidth_variance": 0.26}

# The two metrics drawn side by side inside each configuration slot. Fill is the
# encoding: solid = queue backlog (the effect), hatched = node bandwidth (the
# control).
METRICS = ("queue_variance", "bandwidth_variance")
METRIC_LABELS = {
    "queue_variance": "Queue backlog",
    "bandwidth_variance": "Node bandwidth",
}

GROUP_STEP = 1.0     # distance between configuration centres
BOX_OFFSET = 0.19    # half-distance between the two boxes of one configuration
BOX_WIDTH = 0.30

# Columns run full weight first, then the two single-term removals, so the axis
# reads as an ablation ladder from left to right. Same order as the legend of the
# throughput-cost figure, so a reader who has seen one already knows the other.
GROUP_ORDER = ["SkyFlow"] + [cfg for cfg in CONFIGS if cfg != "SkyFlow"]

# Bold tick labels at 9.5 pt: the two long names do not fit side by side on one
# line under a single axis, so they break after the term and stay full length.
# They name the ablation, not a competitor: each one is the composite weight
# ``W_e = w_R Q_e + V_R p_e`` with that single term removed.
TICK_LABELS = {
    "Throughput-Optimal": "− price\nterm",
    "Cost-Optimal": "− queue\nterm",
    "SkyFlow": "SkyFlow\n(full $W_e$)",
}


def load_samples(path: Path) -> dict[str, dict[str, list[float]]]:
    """Read the long CSV into metric -> config -> sample list."""
    samples: dict[str, dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            samples[row["metric"].strip()][row["config"].strip()].append(float(row["value"]))
    return samples


def write_demo(path: Path, n_samples: int, seed: int) -> None:
    rng = np.random.default_rng(seed)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["config", "metric", "value"])
        for metric, medians in DEMO_MEDIAN.items():
            sigma = DEMO_SIGMA[metric]
            for cfg in CONFIGS:
                median = medians[cfg]
                values = rng.lognormal(np.log(median), sigma, n_samples)
                for value in values:
                    writer.writerow([cfg, metric, f"{value:.4f}"])
    total = len(DEMO_MEDIAN) * len(CONFIGS) * n_samples
    print(f"wrote demo data -> {path} ({total} rows, {n_samples} samples per box)")


def draw_grouped_box(
    ax,
    samples: dict[str, dict[str, list[float]]],
    logy: bool,
    seed: int,
) -> None:
    rng = np.random.default_rng(seed)

    for i, cfg in enumerate(GROUP_ORDER):
        for j, metric in enumerate(METRICS):
            values = samples.get(metric, {}).get(cfg, [])
            if not values:
                continue
            pos = i * GROUP_STEP + (j - 0.5) * 2 * BOX_OFFSET
            solid = metric == "queue_variance"

            bp = ax.boxplot(
                [values], positions=[pos], widths=BOX_WIDTH, whis=1.5,
                patch_artist=True, showfliers=True, manage_ticks=False,
                medianprops={"color": INK, "linewidth": 1.5},
                whiskerprops={"color": INK, "linewidth": 0.9},
                capprops={"color": INK, "linewidth": 0.9},
                flierprops={
                    "marker": "o", "markersize": 3.2,
                    "markerfacecolor": "white", "markeredgecolor": INK,
                    "markeredgewidth": 0.7,
                },
            )
            patch = bp["boxes"][0]
            color = CONFIG_COLORS[cfg]
            patch.set_linewidth(0.9)
            # Both boxes carry the configuration's colour; the fill weight and the
            # hatch tell the two metrics apart, so the pair still reads as one
            # configuration at a glance. Opacity goes into the face colour rather
            # than the whole patch, so the hatch lines and border keep their full
            # colour instead of fading to grey.
            if solid:
                # The effect: solid, full-strength colour.
                patch.set_facecolor(to_rgba(color, BOX_ALPHA["solid"]))
            else:
                # The control: lighter fill under a black hatch, so it is visibly
                # the reference rather than a second equally loud measurement; the
                # hatch stays black instead of fading with the fill.
                patch.set_facecolor(to_rgba(color, BOX_ALPHA["hatched"]))
                patch.set_hatch("////")
            patch.set_edgecolor(INK)

            # Every sample is drawn under its box: with 300 samples the tails
            # are the point, and a box alone hides them. The dots keep the
            # configuration's colour so the hollow control box still belongs to
            # the coloured box next to it.
            jitter = rng.uniform(-BOX_WIDTH * 0.32, BOX_WIDTH * 0.32, len(values))
            ax.scatter(
                np.full(len(values), pos) + jitter, values, s=6,
                color=CONFIG_COLORS[cfg], alpha=0.18, linewidths=0, zorder=1,
            )

    ax.set_xticks([i * GROUP_STEP for i in range(len(GROUP_ORDER))])
    # Bold so the configuration names carry the same weight as the axis titles;
    # the two long names are broken over two lines in TICK_LABELS.
    ax.set_xticklabels(
        [TICK_LABELS.get(cfg, cfg) for cfg in GROUP_ORDER],
        fontsize=9.5, fontweight="bold",
    )
    # Extra side margin: bold names are wider, and the outermost boxes need
    # breathing room from the frame.
    ax.set_xlim(-0.62, (len(GROUP_ORDER) - 1) * GROUP_STEP + 0.62)
    ax.set_ylabel("Variance (Gbps$^2$)")
    if logy:
        ax.set_yscale("log")
    ax.yaxis.grid(True)
    ax.set_axisbelow(True)
    full_frame(ax)


def draw(
    samples: dict[str, dict[str, list[float]]],
    out: str,
    duration: int,
    interval: int,
    window: int,
    logy: bool,
    seed: int,
    width: float,
    height: float,
) -> None:
    apply_style()
    fig, ax = plt.subplots(figsize=(width, height))
    draw_grouped_box(ax, samples, logy, seed)

    top = max((v for metric in samples.values() for cfg in metric.values() for v in cfg), default=1.0)
    bottom = min((v for metric in samples.values() for cfg in metric.values() for v in cfg), default=0.0)
    if logy:
        ax.set_ylim(max(bottom * 0.6, 1e-3), top * 3.0)
    else:
        # Headroom above the tallest bandwidth whisker for the legend, which sits
        # inside the axes rather than under them.
        ax.set_ylim(0, top * 1.15)

    handles = [
        Patch(facecolor=to_rgba("#9E9E9E", BOX_ALPHA["solid"]), edgecolor=INK,
              linewidth=0.9, label=METRIC_LABELS["queue_variance"]),
        Patch(facecolor=to_rgba("#9E9E9E", BOX_ALPHA["hatched"]), edgecolor=INK,
              linewidth=0.9, hatch="////",
              label=METRIC_LABELS["bandwidth_variance"]),
    ]
    ax.legend(
        handles=handles, loc="upper right", ncol=2, fontsize=9.5,
        frameon=True, edgecolor="black", handlelength=1.8, labelspacing=0.55,
        columnspacing=1.6, borderpad=0.6,
    )

    # Fixed margins instead of a tight crop: cropping would trim unequal amounts
    # off the axes and the page would no longer be width x height. Both margins
    # are sized to the single left-hand label plus the tick numbers.
    fig.subplots_adjust(left=0.12, right=0.975, bottom=0.13, top=0.955)
    save(fig, out, tight=False)

    n_samples = max((len(v) for cfg in samples.values() for v in cfg.values()), default=0)
    print(
        f"caption hint: {duration} s run · sampled every {interval} s · "
        f"variance per {window} s window · {n_samples} samples per configuration "
        f"(solid box = queue backlog, hatched box = node bandwidth; "
        f"box = IQR, line = median, whisker = 1.5 IQR, dots = samples)"
    )


def main() -> None:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--data", type=Path, help="CSV: config,metric,value")
    parser.add_argument("--out", default="output/stability", help="output path without extension")
    parser.add_argument("--duration", type=int, default=600, help="seconds per run, quoted in the caption")
    parser.add_argument("--interval", type=int, default=1, help="queue sampling interval in seconds")
    parser.add_argument("--window", type=int, default=10, help="variance window in seconds")
    parser.add_argument("--runs", type=int, default=5, help="repetitions pooled into one box")
    parser.add_argument("--logy", action="store_true", help="log-scale the variance axis")
    parser.add_argument("--width", type=float, default=6.4, help="canvas width in inches")
    parser.add_argument("--height", type=float, default=4.8, help="canvas height in inches")
    parser.add_argument("--seed", type=int, default=7, help="demo-data and jitter seed")
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    args = parser.parse_args()

    if args.write_demo:
        n_samples = args.runs * (args.duration // args.window)
        write_demo(args.write_demo, n_samples, args.seed)
        return
    if not args.data:
        parser.error("pass --data or --write-demo")

    samples = load_samples(args.data)
    if not samples:
        parser.error(f"no rows parsed from {args.data}")
    draw(samples, args.out, args.duration, args.interval, args.window, args.logy, args.seed, args.width, args.height)


if __name__ == "__main__":
    main()
