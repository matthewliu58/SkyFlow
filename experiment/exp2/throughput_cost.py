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

The two baselines are not competing systems. Each one removes a single term of
the composite edge weight ``W_e = w_R Q_e + V_R p_e``: the throughput-optimal
setting keeps the queue term and drops the price term, the cost-optimal setting
does the reverse. So this figure is also the ablation of ``W_e`` — one point per
term removed, with SkyFlow at the knee between them.

Data: long CSV with
``link,config,task_id,task_size_gb,cost_per_gb_usd,throughput_gbps``.
``--write-demo`` emits a CSV with the same schema so the layout can be fixed
before the real measurements exist.

Run:
    python throughput_cost.py --write-demo data/throughput-cost.csv
    python throughput_cost.py --data data/throughput-cost.csv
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
    CONFIG_LABELS,
    CONFIGS,
    CONFIG_COLORS,
    INK,
    MUTED,
    apply_style,
    full_frame,
    save,
)

# Two pairs, because the topology has two source regions (North America, Europe)
# and one destination region (Asia-Pacific). Keys are the data values, labels are what
# the reader sees; unlisted keys still get a panel slot and a raw label.
LINKS = ["north-america-asia-pacific", "europe-asia-pacific"]
LINK_LABELS = {
    "north-america-asia-pacific": "North America→Asia-Pacific",
    "europe-asia-pacific": "Europe→Asia-Pacific",
}

# Marker shape carries the pair, colour carries the configuration. Diamond vs
# triangle differ at any size; two mirrored triangles did not. The colour key in
# the legend uses a pentagon so it never reads as one of the two pair shapes.
LINK_MARKERS = {"europe-asia-pacific": "D", "north-america-asia-pacific": "^"}
# A diamond reads heavier than a triangle at the same point size, so the two
# shapes are tuned to carry the same visual weight.
LINK_MARKER_SIZES = {"europe-asia-pacific": 13.0, "north-america-asia-pacific": 15.5}
CONFIG_KEY_MARKER = "p"

# Per-link level: (cost per GB USD, throughput Gbps) at the Throughput-Optimal
# setting. Only used by --write-demo.
DEMO_LINK_BASE = {
    "north-america-asia-pacific": (0.0260, 2.65),
    "europe-asia-pacific": (0.0340, 3.10),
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


def pareto_front(points: list[tuple[float, float]]) -> list[tuple[float, float]]:
    """Non-dominated (cost, throughput) points, cheapest first.

    Only used to decide *where* the sketched edge runs: the corners it turns at
    are the outermost markers, so the curve follows the data without being a
    fitted model of it.
    """
    eps = 1e-9
    front = []
    for i, (cost, thr) in enumerate(points):
        dominated = any(
            other_cost <= cost + eps
            and other_thr >= thr - eps
            and (other_cost < cost - eps or other_thr > thr + eps)
            for j, (other_cost, other_thr) in enumerate(points)
            if j != i
        )
        if not dominated:
            front.append((cost, thr))
    return sorted(front)


def edge_curve(
    verts: list[tuple[float, float]],
    ax: plt.Axes,
    gap_pt: float = 36.0,
    samples: int = 26,
) -> tuple[np.ndarray, np.ndarray]:
    """Sketch a smooth line just outside the outermost markers.

    The frontier comes out of ``pareto_front`` as a staircase of right-angle
    turns, which reads as a connector between four particular markers. Smoothing
    it with a Catmull-Rom spline and pushing every sample outwards along the
    normal instead gives one soft edge that sits clear of the whiskers: a guide
    to the eye for where the efficient corner lies, not a verdict about which
    marker beats which. The gap is wide on purpose — the line is an indication,
    not a curve fitted through the points.
    """
    disp = ax.transData.transform(np.asarray(verts, dtype=float))
    # Ends duplicated so the spline starts and stops on the real endpoints
    # instead of flying off towards a phantom neighbour.
    p = np.vstack([disp[0], disp, disp[-1]])
    segments = []
    for i in range(1, len(p) - 2):
        p0, p1, p2, p3 = p[i - 1], p[i], p[i + 1], p[i + 2]
        t = np.linspace(0.0, 1.0, samples, endpoint=False).reshape(-1, 1)
        segments.append(
            0.5
            * (
                (2.0 * p1)
                + (-p0 + p2) * t
                + (2.0 * p0 - 5.0 * p1 + 4.0 * p2 - p3) * t**2
                + (-p0 + 3.0 * p1 - 3.0 * p2 + p3) * t**3
            )
        )
    segments.append(disp[-1:])
    curve = np.vstack(segments)

    # The edge climbs to the right, so rotating its tangent by +90 degrees points
    # into the empty "cheaper and faster" corner: the side the line belongs on.
    tangent = np.gradient(curve, axis=0)
    length = np.hypot(tangent[:, 0], tangent[:, 1])
    length[length == 0.0] = 1.0
    normal = np.column_stack([-tangent[:, 1] / length, tangent[:, 0] / length])
    gap = gap_pt * ax.figure.dpi / 72.0
    offset = ax.transData.inverted().transform(curve + normal * gap)
    return offset[:, 0], offset[:, 1]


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

    # Fixed margins instead of a tight crop: cropping would trim unequal amounts
    # off the two axes and the page would no longer be width x height. The margins
    # are sized to the y-axis label and the last x tick label only, so the plot
    # gets the rest of the page's width. Set before anything is drawn, because the
    # sketched edge measures its gap in points against the final axes box.
    fig.subplots_adjust(left=0.115, right=0.965, bottom=0.165, top=0.94)

    x_max = 0.0
    y_max = 0.0
    # (cost per GB, mean throughput) of every marker, kept so the frontier can be
    # computed from exactly the points that were drawn and not from the CSV.
    measured: list[tuple[float, float]] = []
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
            measured.append((price, mean_y))

    # Limits before the edge is sketched, so the gap it keeps from the markers is
    # measured against the axes the reader will see.
    ax.set_xlim(0, (x_max * 1.18) or 1)
    ax.set_ylim(0, (y_max * 1.12) or 1)

    # The efficiency edge, sketched rather than computed point by point: a soft
    # dashed curve running just outside the outermost markers, neutral grey so it
    # stays structure rather than a fourth series. It is a guide to the eye for
    # the corner the data occupies, not a claim that one marker dominates another.
    front = pareto_front(measured)
    if len(front) > 1:
        edge_x, edge_y = edge_curve(front, ax)
        ax.plot(
            edge_x, edge_y, color=MUTED, lw=1.2, ls=(0, (6, 3.2)),
            dash_capstyle="butt", zorder=3, label="Pareto frontier",
        )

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

    ax.set_xlabel("Forwarding cost per GB (USD/GB)")
    ax.set_ylabel("Aggregate throughput (Gbps)")
    ax.yaxis.grid(True)
    ax.set_axisbelow(True)
    full_frame(ax)

    # Two legend groups on one frame: colour rows name the configurations,
    # hollow marker rows name the transfer pairs. The colour rows follow the
    # ablation ladder (full weight first, then the two single-term removals)
    # rather than the draw order, so the legend itself states the comparison.
    # It sits inside the empty band under the clouds rather than outside the
    # axes, so the figure stays one rectangle.
    legend_cfgs = ["SkyFlow"] + [cfg for cfg in CONFIGS if cfg != "SkyFlow"]
    handles = [
        Line2D([], [], marker=CONFIG_KEY_MARKER, linestyle="none", markersize=12.5,
               markerfacecolor=CONFIG_COLORS[cfg], markeredgecolor=INK,
               label=CONFIG_LABELS.get(cfg, cfg))
        for cfg in legend_cfgs
    ] + [
        Line2D([], [], marker=LINK_MARKERS.get(link, "D"), linestyle="none",
               markersize=12.5, markerfacecolor="white", markeredgecolor=INK,
               markeredgewidth=1.1, label=LINK_LABELS.get(link, link))
        for link in links
    ] + [
        Line2D([], [], color=MUTED, lw=1.2, ls=(0, (6, 3.2)), dash_capstyle="butt",
               label="Pareto frontier" if len(front) > 1 else "no frontier (one point)"),
    ]
    ax.legend(
        handles=handles, loc="lower center", bbox_to_anchor=(0.5, 0.02),
        ncol=2, fontsize=10, frameon=True, edgecolor="black",
        handlelength=1.6, handleheight=1.8, columnspacing=1.3,
        handletextpad=0.6, labelspacing=0.55, borderpad=0.55,
    )

    save(fig, out, tight=False)
    print(
        f"caption hint: dot = one task (n={note} per configuration and pair) · "
        "unit price per pair/configuration is fixed by the path · "
        "marker = mean throughput · whisker = ±SD · "
        "the two baselines are W_e with one of its two terms removed · "
        "dashed curve = efficiency edge sketched just outside the markers "
        "(guide to the eye, not a fit)"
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
