#!/usr/bin/env python3
"""Two-panel grouped strip plot for the SkyFlow vs. baselines throughput experiment.

Layout, as specified for the paper figures:

    Panel (a): ~10 GB transfer, drawn as completion time in seconds. Panel (b):
    ~100 GB transfer, drawn as throughput. The prefix names the amount of data
    moved, not a link bandwidth; the tilde marks the order of magnitude.

    The CSVs store a rate, so panel (a) turns it into a duration: one run's
    completion time is the bytes moved (``--size-10g`` GB) divided by that run's
    rate.

    X: 3 links (source region -> destination region) per panel. Inside one link
       group the four schemes sit side by side and every scheme is drawn twice:
           plain fill     GCS->GCS    (Google Cloud Storage to Google Cloud Storage)
           diagonal hatch Vultr->GCS  (Vultr Object Storage to Google Cloud Storage)
       One shared legend on the right names the schemes by colour and the
       storage pairs by fill style.

Every bar is the mean of N runs, but each individual run is also drawn on top as
a jittered dot, so the run-to-run variance of an inter-cloud transfer stays
visible instead of being hidden behind a single mean. A standard-deviation (or
SEM / 95% CI) whisker sits on top of the bar.

The script is data-driven: point ``--data-10g`` / ``--data-100g`` at CSVs
produced by the harness, or ``--data`` for a single-panel figure.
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

# Edit these three lists to change what the figure covers. The data keys stay
# short and lower-case; the axis label per link is what the reader sees.
LINKS = ["asia-us west", "oceania-us west", "europe-us west"]
LINK_LABELS = {
    "asia-us west": "Asia→US West",
    "oceania-us west": "Oceania→US West",
    "europe-us west": "Europe→US West",
}
# GCS = Google Cloud Storage, the official abbreviation for the GCP object
# store. Vultr Object Storage has no standard short form, so the vendor name is
# kept rather than borrowing "S3", which is an AWS product name.
SRC_PAIRS = ["GCS→GCS", "Vultr→GCS"]
# Legend label per storage pair; equals the data key unless the paper wording
# differs from the CSV wording.
SRC_PAIR_LABELS = {"GCS→GCS": "GCS→GCS", "Vultr→GCS": "Vultr→GCS"}
SCHEMES = ["Skyplane", "Rclone", "GST", "SkyFlow"]

# Plain fill vs. diagonal hatching is what tells the two storage pairs apart.
SRC_PAIR_HATCH = {"GCS→GCS": None, "Vultr→GCS": "///"}

SCHEME_COLORS = {
    "Skyplane": "#4C72B0",
    "Rclone": "#DD8452",
    "GST": "#55A868",
    "SkyFlow": "#C44E52",
}

# Bars are slightly translucent so the dots on top stay readable, but opaque
# enough to keep the four scheme colours distinguishable at print size.
BAR_ALPHA = 0.9

# Geometry. One link group is 4 schemes x 2 storage pairs = 8 bars side by
# side. The two bars of one scheme touch (small pair gap) while a wider scheme
# gap separates the colour pairs, so a reader groups them correctly without
# reading the legend. Bars stay narrow for the same reason: wide bars would
# collapse back into "one mean per column" and the dots would merge into a blob.
BAR_W = 0.60
BAR_STEP = 0.66
SCHEME_GAP = 0.30
SCHEME_STEP = len(SRC_PAIRS) * BAR_STEP + SCHEME_GAP
GROUP_WIDTH = (len(SCHEMES) - 1) * SCHEME_STEP + (len(SRC_PAIRS) - 1) * BAR_STEP + BAR_W
GROUP_GAP = 1.60
GROUP_SPAN = GROUP_WIDTH + GROUP_GAP

# Synthetic data: (link, storage pair) -> scheme -> (mean, sd). Only used by
# --write-demo; the spreads are deliberately uneven so the overlay is visible.
DEMO_10G = {
    ("asia-us west", "GCS→GCS"): {"Skyplane": (620, 45), "Rclone": (300, 62), "GST": (545, 76), "SkyFlow": (785, 20)},
    ("asia-us west", "Vultr→GCS"): {"Skyplane": (500, 64), "Rclone": (240, 76), "GST": (410, 92), "SkyFlow": (675, 35)},
    ("oceania-us west", "GCS→GCS"): {"Skyplane": (575, 40), "Rclone": (282, 55), "GST": (468, 66), "SkyFlow": (720, 24)},
    ("oceania-us west", "Vultr→GCS"): {"Skyplane": (455, 68), "Rclone": (220, 72), "GST": (385, 86), "SkyFlow": (640, 31)},
    ("europe-us west", "GCS→GCS"): {"Skyplane": (540, 50), "Rclone": (262, 58), "GST": (442, 70), "SkyFlow": (695, 26)},
    ("europe-us west", "Vultr→GCS"): {"Skyplane": (430, 72), "Rclone": (205, 82), "GST": (360, 98), "SkyFlow": (612, 39)},
}

DEMO_100G = {
    ("asia-us west", "GCS→GCS"): {"Skyplane": (3.10, 0.22), "Rclone": (1.52, 0.30), "GST": (2.70, 0.39), "SkyFlow": (3.90, 0.10)},
    ("asia-us west", "Vultr→GCS"): {"Skyplane": (2.50, 0.31), "Rclone": (1.20, 0.37), "GST": (2.05, 0.45), "SkyFlow": (3.38, 0.17)},
    ("oceania-us west", "GCS→GCS"): {"Skyplane": (2.88, 0.20), "Rclone": (1.41, 0.28), "GST": (2.34, 0.33), "SkyFlow": (3.60, 0.12)},
    ("oceania-us west", "Vultr→GCS"): {"Skyplane": (2.28, 0.33), "Rclone": (1.10, 0.35), "GST": (1.92, 0.42), "SkyFlow": (3.20, 0.15)},
    ("europe-us west", "GCS→GCS"): {"Skyplane": (2.70, 0.26), "Rclone": (1.31, 0.29), "GST": (2.22, 0.36), "SkyFlow": (3.45, 0.14)},
    ("europe-us west", "Vultr→GCS"): {"Skyplane": (2.15, 0.35), "Rclone": (1.02, 0.40), "GST": (1.80, 0.48), "SkyFlow": (3.05, 0.19)},
}


def load_runs(path: Path) -> dict[tuple[str, str, str], list[float]]:
    """Read the long-format CSV: link,src_pair,scheme,run,value."""
    runs: dict[tuple[str, str, str], list[float]] = defaultdict(list)
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            key = (row["link"].strip(), row["src_pair"].strip(), row["scheme"].strip())
            runs[key].append(float(row["value"]))
    return runs


# Megabits in one gigabyte; panel (a) divides the bytes moved by each run's rate.
MBIT_PER_GB = 8000.0


def to_completion_time(
    runs: dict[tuple[str, str, str], list[float]], size_gb: float
) -> dict[tuple[str, str, str], list[float]]:
    """Rewrite per-run Mbps as per-run durations: bytes moved / rate.

    A run that pushed ``size_gb`` GB at ``v`` Mbps needed ``size_gb * 8000 / v``
    seconds, so the bar height becomes a completion time.
    """
    bits = size_gb * MBIT_PER_GB
    return {key: [bits / value for value in values] for key, values in runs.items()}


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


def bar_x(link_idx: int, scheme_idx: int, pair_idx: int) -> float:
    """Centre of one bar inside its link group."""
    return (
        link_idx * GROUP_SPAN
        + scheme_idx * SCHEME_STEP
        + pair_idx * BAR_STEP
        + BAR_W / 2
    )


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


def draw_panel(ax, runs: dict[tuple[str, str, str], list[float]], ylabel: str, title: str, ylim: float | None, args: argparse.Namespace) -> int:
    """Draw one panel: 3 link groups of 4 schemes x 2 storage pairs.

    Returns how many runs sit above ``ylim`` and are therefore left undrawn.
    """
    rng = np.random.default_rng(args.seed)

    peak = 0.0
    for li, link in enumerate(LINKS):
        for k, scheme in enumerate(SCHEMES):
            for pi, pair in enumerate(SRC_PAIRS):
                values = runs.get((link, pair, scheme))
                if not values:
                    continue
                peak = max(peak, max(values))
                x = bar_x(li, k, pi)
                mean = float(np.mean(values))
                err = error_value(values, args.err)

                ax.bar(
                    x, mean, width=BAR_W, color=SCHEME_COLORS[scheme],
                    alpha=BAR_ALPHA, edgecolor="black", linewidth=0.7,
                    hatch=SRC_PAIR_HATCH[pair], zorder=2,
                )
                ax.errorbar(
                    x, mean, yerr=err, fmt="none", ecolor="#222222",
                    elinewidth=0.9, capsize=3.0, capthick=0.9, zorder=4,
                )
                jitter = rng.uniform(-BAR_W * 0.22, BAR_W * 0.22, len(values))
                ax.scatter(
                    np.full(len(values), x) + jitter, values, s=24,
                    color="#111111", alpha=0.85, linewidths=0, zorder=6,
                )

        # One bold link label centred under the whole 8-bar group.
        ax.text(
            li * GROUP_SPAN + GROUP_WIDTH / 2, -0.065,
            LINK_LABELS.get(link, link), ha="center", va="top",
            fontsize=11, fontweight="bold", transform=ax.get_xaxis_transform(),
        )

    ax.set_xticks([])
    ax.set_xlim(-0.4, len(LINKS) * GROUP_SPAN - GROUP_GAP + 0.4)
    if ylim:
        ax.set_ylim(0, ylim)
        undrawn = sum(1 for values in runs.values() for value in values if value > ylim)
    else:
        ax.set_ylim(0, peak * 1.12 if peak else 1.0)
        undrawn = 0
    ax.set_ylabel(ylabel, fontsize=12, fontweight="bold")
    if title:
        ax.set_title(title, fontsize=13, pad=10)
    ax.yaxis.grid(True, ls=":", lw=0.6, color="#bbbbbb", zorder=1)
    ax.set_axisbelow(True)
    # Full box: all four spines stay visible, matching the paper template.
    for side in ("top", "right", "bottom", "left"):
        ax.spines[side].set_visible(True)
        ax.spines[side].set_linewidth(0.9)
        ax.spines[side].set_color("black")
    return undrawn


def plot(panels: list[tuple[dict[tuple[str, str, str], list[float]], str, str, float | None]], args: argparse.Namespace) -> None:
    """Lay out one or two panels side by side and share the legend on the right."""
    plt.rcParams["hatch.linewidth"] = 0.9
    # Wide and short, matching the reference figure page: two panels plus a
    # legend on the right land at roughly 4.1:1 after the tight bbox crop.
    fig, axes = plt.subplots(1, len(panels), figsize=(7.8 * len(panels), 3.95), squeeze=False)
    undrawn = 0
    for ax, (runs, ylabel, title, ylim) in zip(axes[0], panels):
        undrawn += draw_panel(ax, runs, ylabel, title, ylim, args)
    if undrawn:
        print(f"note: {undrawn} run(s) sit above the y-axis cap and are not drawn")

    handles = [
        Patch(facecolor=SCHEME_COLORS[s], alpha=BAR_ALPHA, edgecolor="black", label=s)
        for s in SCHEMES
    ] + [
        Patch(facecolor="white", edgecolor="black", hatch=SRC_PAIR_HATCH[p], label=SRC_PAIR_LABELS[p])
        for p in SRC_PAIRS
    ]
    fig.legend(
        handles=handles, loc="center left", bbox_to_anchor=(0.885, 0.5),
        frameon=True, edgecolor="black", fontsize=11.5, handlelength=1.7,
        labelspacing=0.9,
    )
    fig.subplots_adjust(left=0.055, right=0.855, bottom=0.165, top=0.895, wspace=0.16)

    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    for ext in ("png", "pdf"):
        target = out.with_suffix("." + ext)
        fig.savefig(target, dpi=args.dpi, bbox_inches="tight")
        print(f"wrote {target}")
    plt.close(fig)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--data", type=Path, help="single-panel CSV: link,src_pair,scheme,run,value")
    parser.add_argument("--data-10g", type=Path, help="CSV for panel (a), ~10 GB transfer")
    parser.add_argument("--data-100g", type=Path, help="CSV for panel (b), ~100 GB transfer")
    parser.add_argument("--out", default="output/throughput-comparison", help="output path without extension; the default names the figure after its content")
    parser.add_argument("--err", choices=["sd", "sem", "ci"], default="sd", help="whisker meaning")
    parser.add_argument("--ylabel", default="Throughput (Mbps)", help="y label in single-panel mode")
    parser.add_argument("--ylabel-10g", default="Completion time (s)", help="y label of panel (a)")
    parser.add_argument("--ylabel-100g", default="Throughput (Gbps)", help="y label of panel (b)")
    parser.add_argument("--size-10g", type=float, default=10.0, help="GB moved in panel (a); completion time = size / rate")
    parser.add_argument("--ylim", type=float, help="y-axis cap in single-panel mode; unset means auto")
    parser.add_argument("--ylim-10g", type=float, help="y-axis cap of panel (a); unset means auto")
    parser.add_argument("--ylim-100g", type=float, help="y-axis cap of panel (b); unset means auto")
    parser.add_argument("--title", default="", help="panel title in single-panel mode")
    parser.add_argument("--note", default="5", help="run count quoted in the caption hint")
    parser.add_argument("--seed", type=int, default=7, help="jitter seed; fixed so figures are reproducible")
    parser.add_argument("--dpi", type=int, default=300)
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    parser.add_argument("--demo-scale", choices=["10g", "100g"], default="10g")
    parser.add_argument("--demo-runs", type=int, default=5)
    args = parser.parse_args()

    if args.write_demo:
        write_demo(args.write_demo, args.demo_scale, args.demo_runs, args.seed)
        return

    panels = []
    specs = []
    if args.data_10g:
        specs.append((args.data_10g, args.ylabel_10g, "~10 GB transfer", True, args.ylim_10g))
    if args.data_100g:
        specs.append((args.data_100g, args.ylabel_100g, "~100 GB transfer", False, args.ylim_100g))

    if specs:
        for idx, (path, ylabel, title, as_time, ylim) in enumerate(specs):
            runs = load_runs(path)
            if not runs:
                parser.error(f"no rows parsed from {path}")
            if as_time:
                runs = to_completion_time(runs, args.size_10g)
            panels.append((runs, ylabel, f"({chr(ord('a') + idx)}) {title}", ylim))
    elif args.data:
        runs = load_runs(args.data)
        if not runs:
            parser.error(f"no rows parsed from {args.data}")
        panels.append((runs, args.ylabel, args.title, args.ylim))
    else:
        parser.error("pass --data, --data-10g/--data-100g, or --write-demo")

    print(f"caption hint: bar = mean · dots = individual runs (n={args.note}) · whisker = {args.err.upper()}")
    plot(panels, args)


if __name__ == "__main__":
    main()
