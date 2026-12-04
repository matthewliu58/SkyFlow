"""Figure 4: elastic scaling turns the CBV signal into absorbed jitter.

Two panels, one shared timeline, one legend column on the far right of the canvas.

* (a) egress bandwidth of every proxy node. Before the scale-out the traces are
  wide: the fast routing loop keeps switching paths and the proxies keep
  absorbing the bursts. After the slow loop sees CBV cross its threshold and
  adds capacity (+10%), the same traces get visibly quieter at a slightly higher
  level — the capacity is doing the damping, not the load disappearing.
* (b) the two queues per node, the pair the control actually reads:
  the backlog Q(t) (Eq. 2, solid, left axis) that the fast loop uses for path
  and rate decisions, and the volatility queue Z(t) (Eq. 5, dashed, right axis,
  i.e. CVB) whose threshold fires the slow loop. The backlog only dips after the
  capacity arrives; CBV starts falling as soon as it does.

The reading the figure has to support: CBV crosses its threshold *before* the
throughput visibly degrades, scaling fires once, and both the bandwidth jitter
and the backlog oscillation drop afterwards — the stability gain is bought with
one 10% capacity step, not with a permanent over-provision.

Data: long CSV with ``time_s,proxy,egress_gbps,backlog_gb,cbv``. The scale-out
epoch is detected from the data as the first sample where any proxy's CBV
reaches ``--threshold``, so a real trace needs no extra event column.

Run:
    python elastic_scaling.py --write-demo data/elastic-scaling.csv
    python elastic_scaling.py --data data/elastic-scaling.csv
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
from matplotlib.patches import Patch
from matplotlib.ticker import MultipleLocator

from figure_style import DIVIDER, GRID, INK, MUTED, apply_style, full_frame, save

# The three middle-tier proxies of the topology figure, west to east, so the
# node names match the topology and the paper's deployment.
PROXIES = ["London", "Frankfurt", "Milan"]

# Colours keep the shared palette; here they encode the node, not a configuration.
PROXY_COLORS = {
    "London": "#4C72B0",
    "Frankfurt": "#DD8452",
    "Milan": "#C44E52",
}

# Synthetic levels. Egress in Gbps, backlog in GB, CBV in the normalised unit the
# threshold is quoted in (1.0 = the trigger).
DEMO_EGRESS = {"London": 1.95, "Frankfurt": 2.25, "Milan": 2.60}
DEMO_BACKLOG = {"London": 0.34, "Frankfurt": 0.42, "Milan": 0.52}

# Amplitude of the oscillation before / after the capacity step, and the capacity
# step itself. The post-scaling level is higher because the extra VMs are also
# carrying more of the offered load, which is the point: quieter *and* not slower.
DEMO_JITTER = {"egress_before": 0.165, "egress_after": 0.030,
               "backlog_before": 0.050, "backlog_after": 0.013}
CAPACITY_STEP = 1.10

# CBV ramps up to the threshold and only then is it crossed; afterwards each node
# unwinds at its own rate because the added capacity meets a different local load.
DEMO_CBV_KNEE = 0.98
DEMO_CBV_DECAY = {"London": 0.50, "Frankfurt": 0.62, "Milan": 0.74}

# A large filled area needs a touch more contrast than the shared band grey to
# stay visible against white paper, so this figure keeps its own value.
POST_FILL = "#F0F0F0"

DURATION = 600.0
SAMPLE = 5.0
SCALE_AT = 240.0


def load_series(path: Path) -> dict[str, dict[str, list[float]]]:
    """Read the long CSV into proxy -> column -> ordered samples."""
    series: dict[str, dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    with path.open(newline="") as fh:
        for row in csv.DictReader(fh):
            proxy = row["proxy"].strip()
            for column in ("time_s", "egress_gbps", "backlog_gb", "cbv"):
                series[proxy][column].append(float(row[column]))
    return series


def _ar1(rng: np.random.Generator, n: int, sigma: float, rho: float = 0.72) -> np.ndarray:
    """Correlated noise: jitter in a queueing system is not white."""
    out = np.zeros(n)
    for i in range(1, n):
        out[i] = rho * out[i - 1] + rng.normal(0.0, sigma)
    return out


def write_demo(path: Path, seed: int) -> None:
    rng = np.random.default_rng(seed)
    times = np.arange(0.0, DURATION + SAMPLE, SAMPLE)
    n = len(times)
    after = times >= SCALE_AT

    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["time_s", "proxy", "egress_gbps", "backlog_gb", "cbv"])
        for k, proxy in enumerate(PROXIES):
            egress = np.where(
                after,
                DEMO_EGRESS[proxy] * CAPACITY_STEP
                + _ar1(rng, n, DEMO_JITTER["egress_after"])
                + 0.02 * np.sin(times / 9.0 + k),
                DEMO_EGRESS[proxy]
                + _ar1(rng, n, DEMO_JITTER["egress_before"])
                + 0.06 * np.sin(times / 23.0 + 2 * k),
            )
            backlog = np.where(
                after,
                DEMO_BACKLOG[proxy] * 0.55 + _ar1(rng, n, DEMO_JITTER["backlog_after"]),
                DEMO_BACKLOG[proxy]
                + _ar1(rng, n, DEMO_JITTER["backlog_before"])
                # The path switching rings the backlog more and more before the
                # step, matching the amplification described in Sec. 2.2.
                + DEMO_BACKLOG[proxy] * 0.45 * (times / SCALE_AT) ** 2
                * np.sin(times / 7.5 + k),
            )
            # CBV accumulates the |dQ| and only unwinds once capacity is added.
            # It is built to reach the threshold exactly at the scaling epoch, so
            # the marker sits where the slow loop actually reacts.
            ramp = np.clip(times / SCALE_AT, 0.0, 1.0)
            cbv = np.where(
                after,
                np.exp(-(times - SCALE_AT) / (DURATION * DEMO_CBV_DECAY[proxy] / 3.2)),
                DEMO_CBV_KNEE * ramp ** 1.5,
            )
            for t, e, b, c in zip(times, egress, backlog, cbv):
                writer.writerow([f"{t:.0f}", proxy, f"{e:.4f}", f"{b:.4f}", f"{max(c, 0.0):.4f}"])
    rows = n * len(PROXIES)
    print(f"wrote demo data -> {path} ({rows} rows, {len(PROXIES)} proxies, step {SAMPLE:.0f} s)")


def _trigger_time(series: dict[str, dict[str, list[float]]], threshold: float) -> float:
    """First sample time where any proxy's CBV reaches the threshold."""
    hits = [
        t
        for proxy in series.values()
        for t, c in zip(proxy["time_s"], proxy["cbv"])
        if c >= threshold
    ]
    return min(hits) if hits else float("nan")


def draw(series: dict[str, dict[str, list[float]]], out: str, threshold: float,
         width: float, height: float) -> None:
    apply_style()
    fig, (ax_bw, ax_q) = plt.subplots(
        1, 2, figsize=(width, height), sharex=True,
        gridspec_kw={"width_ratios": [1.0, 1.0]},
    )
    ax_cbv = ax_q.twinx()

    trigger = _trigger_time(series, threshold)
    times = next(iter(series.values()))["time_s"]

    # Post-scaling window: the thing to compare the left half against. Drawn under
    # the data in both panels so the two halves read as one experiment.
    if np.isfinite(trigger):
        for ax in (ax_bw, ax_q):
            ax.axvspan(trigger, times[-1], color=POST_FILL, alpha=1.0, zorder=0)
            ax.axvline(trigger, color=DIVIDER, linestyle=(0, (4, 3)), linewidth=1.0, zorder=2)

    for proxy, color in PROXY_COLORS.items():
        data = series.get(proxy)
        if not data:
            continue
        ax_bw.plot(data["time_s"], data["egress_gbps"], color=color, linewidth=1.05,
                   zorder=4, label=proxy)
        ax_q.plot(data["time_s"], data["backlog_gb"], color=color, linewidth=1.2,
                  zorder=4, label=proxy)
        ax_cbv.plot(data["time_s"], data["cbv"], color=color, linewidth=1.0,
                    linestyle="--", zorder=3, label=proxy)

    # CBV threshold: the slow loop's decision boundary, in the right axis unit.
    ax_cbv.axhline(threshold, color=MUTED, linestyle=(0, (1, 2)), linewidth=1.2, zorder=5)
    cbv_top = max((max(p["cbv"]) for p in series.values()), default=threshold * 1.2)
    ax_cbv.set_ylim(0.0, max(cbv_top, threshold) * 1.30)
    # A short axis cannot afford the automatic extra decimal: keep the tick
    # spacing the axis would have chosen but round the labels to one digit.
    ax_cbv.yaxis.set_major_locator(MultipleLocator(0.2))
    ax_cbv.annotate(
        "CBV threshold", xy=(times[0], threshold), xytext=(4, 4),
        textcoords="offset points", ha="left", va="bottom",
        fontsize=8.5, color=MUTED,
    )

    if np.isfinite(trigger):
        # One marker per panel, on the frame edge, so the shared epoch is obvious
        # without a third legend entry.
        for ax in (ax_bw, ax_q):
            ax.annotate(
                "scale-out", xy=(trigger, 0.975),
                xycoords=("data", "axes fraction"), xytext=(5, 0),
                textcoords="offset points", ha="left", va="top",
                fontsize=8.5, color=INK,
            )

    ax_bw.set_xlabel("Time (s)")
    ax_bw.xaxis.set_major_locator(MultipleLocator(100))
    # Wrapped on purpose: a shallow panel is shorter than a single-line label, so
    # "Egress bandwidth (Gbps)" would be clipped at the canvas edge.
    ax_bw.set_ylabel("Egress\nbandwidth\n(Gbps)")
    ax_q.set_xlabel("Time (s)")
    ax_q.set_ylabel("Queue\nbacklog\n(GB)")
    ax_cbv.set_ylabel("CBV", color=INK)
    ax_cbv.spines["right"].set_linewidth(0.9)
    ax_cbv.spines["right"].set_color(INK)
    ax_cbv.tick_params(axis="y", colors=INK)

    for ax in (ax_bw, ax_q):
        ax.set_xlim(times[0], times[-1])
        ax.yaxis.grid(True)
        ax.set_axisbelow(True)
        full_frame(ax)
    # Panel letters, under the frame like a paper figure.
    for ax, letter in ((ax_bw, "(a) proxy egress"), (ax_q, "(b) two queues per node")):
        ax.set_title(letter, fontsize=11, fontweight="bold", pad=6)

    # One legend for the whole figure, in the column on the far right of the
    # canvas: node colour first, then the encodings both panels share. The text
    # is kept short because the column has to fit the page width, not overflow
    # it -- a legend cropped at the canvas edge is worse than a terse one.
    handles = [
        Line2D([], [], color=PROXY_COLORS[p], linewidth=1.8, label=p)
        for p in PROXIES if p in series
    ] + [
        Line2D([], [], color=INK, linewidth=1.3, label="Backlog Q(t)"),
        Line2D([], [], color=INK, linewidth=1.1, linestyle="--", label="CBV Z(t)"),
        Line2D([], [], color=MUTED, linewidth=1.2, linestyle=(0, (1, 2)),
               label="CBV threshold"),
        Line2D([], [], color=DIVIDER, linewidth=1.0, linestyle=(0, (4, 3)),
               label="Scale-out (+10% VMs)"),
        Patch(facecolor=POST_FILL, edgecolor=GRID, linewidth=0.8,
              label="Post-scaling"),
    ]
    fig.legend(
        handles=handles, loc="center right", bbox_to_anchor=(0.995, 0.5),
        ncol=1, fontsize=8.8, frameon=True, edgecolor="black",
        handlelength=2.0, labelspacing=0.62, borderpad=0.6,
    )

    # Fixed margins, no tight crop: the legend column and the three y labels all
    # live inside the canvas, so their room is reserved here rather than guessed
    # by the cropper. A wide, shallow canvas keeps each panel wider than tall,
    # which is what a time series wants: more timeline, less vertical stretch.
    fig.subplots_adjust(left=0.105, right=0.74, bottom=0.185, top=0.875, wspace=0.42)
    save(fig, out, tight=False)

    print(
        f"caption hint: {DURATION:.0f} s run, sampled every {SAMPLE:.0f} s · "
        f"CBV threshold {threshold:g} crossed at t≈{trigger:.0f} s → one scale-out "
        f"epoch (+10% capacity) · shaded = post-scaling window · "
        f"(a) egress per proxy, (b) backlog Q left / CBV Z right"
    )


def main() -> None:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--data", type=Path, help="CSV: time_s,proxy,egress_gbps,backlog_gb,cbv")
    parser.add_argument("--out", default="output/elastic-scaling", help="output path without extension")
    parser.add_argument("--threshold", type=float, default=1.0, help="CBV threshold that fires the slow loop")
    parser.add_argument("--width", type=float, default=10.0, help="canvas width in inches")
    parser.add_argument("--height", type=float, default=2.7, help="canvas height in inches")
    parser.add_argument("--seed", type=int, default=11, help="demo-data seed; fixed for reproducibility")
    parser.add_argument("--write-demo", type=Path, help="emit a synthetic CSV instead of plotting")
    args = parser.parse_args()

    if args.write_demo:
        write_demo(args.write_demo, args.seed)
        return
    if not args.data:
        parser.error("pass --data or --write-demo")

    series = load_series(args.data)
    if not series:
        parser.error(f"no rows parsed from {args.data}")
    draw(series, args.out, args.threshold, args.width, args.height)


if __name__ == "__main__":
    main()
