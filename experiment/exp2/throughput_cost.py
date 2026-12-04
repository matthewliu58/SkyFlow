"""Figure 1: does SkyFlow buy throughput without paying for it?

One axes, one vertical strip per (transfer pair, configuration). X is the
forwarding cost per GB, which is not a measured quantity that varies run to run:
it is the unit price of the path the configuration chose, so every task of that
pair/configuration sits at the same x. What does vary is the throughput a task
achieves, so the tasks stack vertically at that price and the large marker is
their mean with a standard-deviation whisker.

Colour is the configuration and marker shape is the transfer pair, which is the
only way to keep two pairs legible in one plot: the pair sets the price level
(the path fixes the unit cost), so the pairs sit in separate columns of the
x axis, and within a pair the three configurations spread left-to-right by price
and top-to-bottom by throughput the way the claim predicts.

Individual tasks are drawn as faint jittered dots behind the mean marker: the
throughput spread is the thing being shown, and hiding it behind a single mean
would remove the evidence. The x jitter is cosmetic only and does not mean the
price varies.

Data: long CSV with
``link,config,task_id,task_size_gb,cost_per_gb_usd,throughput_gbps``.
``--write-demo`` emits a CSV with the same schema so the layout can be fixed
before the real measurements exist.

Run:
    python throughput_cost.py --write-demo data/throughput-cost.csv
    python throughput_cost.py --data data/throughput-cost.csv
    python throughput_cost.py --data data/throughput-cost.csv --task-dots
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
from matplotlib.lines import Line2D

from figure_style import (
    CONFIGS,
    CONFIG_COLORS,
    INK,
    MUTED,
    apply_style,
    full_frame,
    save,
)

# Two pairs, because the topology has two source regions (Asia, North America)
# and one destination region (Europe). Keys are the data values, labels are what
# the reader sees; unlisted keys still get a panel slot and a raw label.
LINKS = ["asia-europe", "north-america-europe"]
LINK_LABELS = {
    "asia-europe": "Asia→Europe",
    "north-america-europe": "North America→Europe",
}

# Marker shape carries the pair, colour carries the configuration. Diamond vs
# triangle differ at any size; two mirrored triangles did not. The colour key in
# the legend uses a pentagon so it never reads as one of the two pair shapes.
LINK_MARKERS = {"asia-europe": "D", "north-america-europe": "^"}
# A diamond reads heavier than a triangle at the same point size, so the two
# shapes are tuned to carry the same visual weight.
LINK_MARKER_SIZES = {"asia-europe": 16.0, "north-america-europe": 19.0}
CONFIG_KEY_MARKER = "p"

# Per-link level: (cost per GB USD, throughput Gbps) at the Throughput-Optimal
# setting. Only used by --write-demo.
DEMO_LINK_BASE = {
    "asia-europe": (0.0340, 3.10),
    "north-america-europe": (0.0260, 2.65),
}

# Configuration deviation from that level: (cost factor, throughput factor).
DEMO_CONFIG_FACTOR = {
    "Throughput-Optimal": (1.00, 1.00),
    "Cost-Optimal": (0.55, 0.52),
    "SkyFlow": (0.62, 0.97),
}

# Per-size deviation: a ~10 GB transfer pays for ramp-up, a ~100 GB one
# amortises it, so the same price buys less throughput on a small task.
SIZE_FACTOR = {10: (1.0, 0.93), 100: (1.0, 1.06)}

# Relative spread of one task's throughput around its size-adjusted level.
TASK_SPREAD = (0.0, 0.05)

SMALL_SHARE = 0.70

# Horizontal jitter of the task dots, in USD/GB. Cosmetic only: the unit price
# of a path does not vary between tasks, the dots would otherwise stack into an
# unreadable vertical line.
TASK_JITTER = 4e-4

# Fixed seed for the jitter only, so two runs of the script produce the same
# picture; it does not touch the data.
JITTER_SEED = 0


def load_tasks(path: Path) -> dict[str, dict[str, list[tuple[float, float, float]]]]:
    """Read the long CSV into link -> config -> [(size GB, cost, throughput)]."""
    tasks: dict[str, dict[str, list[tuple[float, float, float]]]] = defaultdict(
        lambda: defaultdict(list)
    )
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            tasks[row["link"].strip()][row["config"].strip()].append(
                (
                    float(row["task_size_gb"]),
                    float(row["cost_per_gb_usd"]),
                    float(row["throughput_gbps"]),
                )
            )
    return tasks


def write_demo(path: Path, n_tasks: int, seed: int) -> None:
    rng = np.random.default_rng(seed)
    n_small = int(round(n_tasks * SMALL_SHARE))
    sizes = [10] * n_small + [100] * (n_tasks - n_small)

    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(
            ["link", "config", "task_id", "task_size_gb", "cost_per_gb_usd", "throughput_gbps"]
        )
        for link in LINKS:
            base_cost, base_thr = DEMO_LINK_BASE[link]
            for cfg in CONFIGS:
                cost_factor, thr_factor = DEMO_CONFIG_FACTOR[cfg]
                for idx, size in enumerate(sizes, start=1):
                    size_cost, size_thr = SIZE_FACTOR[size]
                    # The unit price is a property of the path, not of the task:
                    # one value per (pair, configuration), no noise, no size
                    # effect. Only the attainable throughput varies by task.
                    cost = base_cost * cost_factor
                    thr = base_thr * thr_factor * size_thr * max(0.1, rng.normal(1.0, TASK_SPREAD[1]))
                    writer.writerow(
                        [
                            link,
                            cfg,
                            f"{link[:2]}-{cfg[:2].lower()}-{idx:03d}",
                            size,
                            f"{cost:.5f}",
                            f"{thr:.3f}",
                        ]
                    )
    print(
        f"wrote demo data -> {path} "
        f"({len(LINKS) * len(CONFIGS) * n_tasks} tasks, {n_small} small + {n_tasks - n_small} large each)"
    )


def link_order(tasks: dict[str, dict[str, list[tuple[float, float, float]]]]) -> list[str]:
    """Known pairs first, in the order the text discusses them; extras appended."""
    known = [link for link in LINKS if link in tasks]
    return known + sorted(link for link in tasks if link not in LINKS)


def draw(
    tasks: dict[str, dict[str, list[tuple[float, float, float]]]],
    out: str,
    note: str,
    width: float,
    height: float,
) -> None:
    apply_style()
    links = link_order(tasks)
    # Landscape canvas, like the other exp2 figures: one page size for all four
    # so the paper can place any of them on the same column width.
    fig, ax = plt.subplots(figsize=(width, height))
    jitter_rng = np.random.default_rng(JITTER_SEED)

    x_max = 0.0
    y_max = 0.0
    for link in links:
        marker = LINK_MARKERS.get(link, "D")
        marker_size = LINK_MARKER_SIZES.get(link, 10.5)
        for cfg in CONFIGS:
            rows = tasks[link].get(cfg, [])
            if not rows:
                continue
            color = CONFIG_COLORS[cfg]
            costs = [cost for _, cost, _ in rows]
            thrs = [thr for _, _, thr in rows]

            # The unit price belongs to the path, not to the task: one x per
            # pair/configuration. Averaging is only a guard against a harness
            # that reports the same price with rounding noise.
            price = float(np.mean(costs))

            # Tasks stack at that price; the horizontal jitter is a drawing aid
            # so the dots can be told apart, not a claim that price varies.
            ax.scatter(
                price + jitter_rng.uniform(-TASK_JITTER, TASK_JITTER, len(thrs)),
                thrs, s=14, marker=marker, facecolors=color,
                edgecolors="none", alpha=0.32, zorder=2,
            )

            mean_y = float(np.mean(thrs))
            sd_y = float(np.std(thrs, ddof=1)) if len(thrs) > 1 else 0.0

            # Only the y axis is measured over the tasks, so only y gets a
            # whisker; an x whisker would suggest the unit price fluctuates.
            ax.errorbar(
                price, mean_y, yerr=sd_y, fmt="none",
                ecolor=INK, elinewidth=1.0, capsize=4.0, capthick=1.0, zorder=4,
            )
            ax.plot(
                price, mean_y, marker=marker, markersize=marker_size,
                linestyle="none", markerfacecolor=color, markeredgecolor=INK,
                markeredgewidth=1.1, zorder=5,
            )
            x_max = max(x_max, price)
            y_max = max(y_max, max(thrs))

    # The corner the figure is arguing about, drawn as an arrow so the direction
    # "cheaper and faster" is explicit instead of implied by a floating label.
    # A ``simple`` patch is used rather than a thin stroked line: the shaft is a
    # polygon, so the marker is short, wide and heavy-headed instead of a
    # hairline that disappears at print size. It is outlined rather than filled
    # so it stays a quiet annotation next to the coloured data.
    ax.annotate(
        "better", xy=(0.045, 0.955), xycoords="axes fraction",
        xytext=(0.105, 0.885), textcoords="axes fraction",
        ha="left", va="center", fontsize=11, color=INK,
        arrowprops={"arrowstyle": "simple,head_length=0.55,head_width=0.85,tail_width=0.28",
                    "facecolor": "white", "edgecolor": INK,
                    "linewidth": 0.9, "mutation_scale": 18,
                    "shrinkA": 6, "shrinkB": 0},
    )

    ax.set_xlim(0, (x_max * 1.18) or 1)
    ax.set_ylim(0, (y_max * 1.12) or 1)
    ax.set_xlabel("Forwarding cost per GB (USD/GB)")
    ax.set_ylabel("Aggregate throughput (Gbps)")
    ax.yaxis.grid(True)
    ax.set_axisbelow(True)
    full_frame(ax)

    # Two legend groups on one frame: colour rows name the configurations,
    # hollow marker rows name the transfer pairs. The rows are self-explanatory,
    # so there is no title repeating what the swatches already show. It sits
    # inside the empty band under the clouds rather than outside the axes, so
    # the figure stays one rectangle.
    handles = [
        Line2D([], [], marker=CONFIG_KEY_MARKER, linestyle="none", markersize=15,
               markerfacecolor=CONFIG_COLORS[cfg], markeredgecolor=INK, label=cfg)
        for cfg in CONFIGS
    ] + [
        Line2D([], [], marker=LINK_MARKERS.get(link, "D"), linestyle="none",
               markersize=15, markerfacecolor="white", markeredgecolor=INK,
               markeredgewidth=1.1, label=LINK_LABELS.get(link, link))
        for link in links
    ]
    ax.legend(
        handles=handles, loc="lower center", bbox_to_anchor=(0.5, 0.02),
        ncol=2, fontsize=10, frameon=True, edgecolor="black",
        handlelength=1.6, handleheight=1.8, columnspacing=1.3,
        handletextpad=0.6, labelspacing=0.55, borderpad=0.55,
    )

    # Fixed margins instead of a tight crop: cropping would trim unequal amounts
    # off the two axes and the page would no longer be width x height. The margins
    # are sized to the y-axis label and the last x tick label only, so the plot
    # gets the rest of the page's width.
    fig.subplots_adjust(left=0.115, right=0.965, bottom=0.165, top=0.94)
    save(fig, out, tight=False)
    print(
        f"caption hint: dot = one task (n={note} per configuration and pair) · "
        "unit price per pair/configuration is fixed by the path · "
        "marker = mean throughput · whisker = ±SD"
    )


def main() -> None:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--data", type=Path, help="CSV: link,config,task_id,task_size_gb,cost_per_gb_usd,throughput_gbps")
    parser.add_argument("--out", default="output/throughput-cost", help="output path without extension")
    parser.add_argument("--note", default="20", help="task count per configuration and pair, quoted in the caption hint")
    parser.add_argument("--width", type=float, default=6.4, help="canvas width in inches")
    parser.add_argument("--height", type=float, default=4.8, help="canvas height in inches")
    parser.add_argument("--seed", type=int, default=7, help="demo-data seed; fixed for reproducibility")
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    parser.add_argument("--demo-tasks", type=int, default=20, help="tasks per configuration and pair for --write-demo")
    args = parser.parse_args()

    if args.write_demo:
        write_demo(args.write_demo, args.demo_tasks, args.seed)
        return
    if not args.data:
        parser.error("pass --data or --write-demo")

    tasks = load_tasks(args.data)
    if not tasks:
        parser.error(f"no rows parsed from {args.data}")
    draw(tasks, args.out, args.note, args.width, args.height)


if __name__ == "__main__":
    main()
