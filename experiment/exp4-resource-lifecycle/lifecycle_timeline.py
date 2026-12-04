#!/usr/bin/env python3
"""Fig. 1 - how a burst is served: demand on top, node lifecycle below.

The two panels share one time axis, and every burst is shaded on both of them, so the
reader can follow a single event from "demand goes over capacity" to "the node does
something". The actions on the bottom panel are labelled at the moments they happen:

    cold start   the first burst has no VM at all - one is created and bootstrapped
    wake         the second burst finds the parked VM inside its retention window
    release      the temporary instance added during a burst is deleted afterwards

What the figure is meant to show: a burst is absorbed by *reusing* the parked VM (the
VM count does not change when the node goes DORMANT -> TRIGGERED), not by creating a new
one. The cheap part is the reuse; the expensive part is the first cold start only.

    python lifecycle_timeline.py --write-demo
    python lifecycle_timeline.py
"""

from __future__ import annotations

import argparse
import csv
from pathlib import Path

import matplotlib.pyplot as plt
from matplotlib.patches import Patch

import demo_data
import figure_style as fs

BAND_LO, BAND_HI = 2.42, 2.84  # state band sits above the VM step line
MIN_BAND_LABEL = 260.0  # seconds; narrower segments cannot hold a word
ACTION_Y = 2.02  # label row between the VM line and the state band


def read_rows(path: Path) -> list[dict]:
    with path.open(newline="") as fh:
        return list(csv.DictReader(fh))


def bursts_of(t: list[float], load: list[float]) -> list[tuple[float, float]]:
    """Contiguous stretches where demand exceeds link capacity (load > 1.0).

    Derived from the trace rather than from demo_data.BURSTS so the same code works on
    a real trace.
    """
    out: list[tuple[float, float]] = []
    start = None
    for ti, li in zip(t, load):
        if li > 1.0 and start is None:
            start = ti
        elif li <= 1.0 and start is not None:
            out.append((start, ti))
            start = None
    if start is not None:
        out.append((start, t[-1]))
    return out


def draw(trace, events, out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, (ax_load, ax_fsm) = plt.subplots(
        2,
        1,
        figsize=(width, height),
        sharex=True,
        gridspec_kw={"height_ratios": [1.0, 1.0]},
    )
    fs.full_frame(ax_load)
    fs.full_frame(ax_fsm)

    t = [float(r["time_s"]) for r in trace]
    load = [float(r["offered_load"]) for r in trace]
    bursts = bursts_of(t, load)

    # --- demand -------------------------------------------------------------------
    ax_load.plot(t, load, color=fs.INK, lw=1.15, zorder=3)
    ax_load.fill_between(t, load, 1.0, where=[v > 1.0 for v in load], color=fs.COLD,
                         alpha=0.30, lw=0, zorder=2, interpolate=True)
    ax_load.axhline(1.0, color=fs.INK, ls="--", lw=1.0, zorder=4)
    ax_load.text(t[0] + 25, 1.03, "link capacity", ha="left", va="bottom", fontsize=8.4,
                 color=fs.INK, bbox=dict(boxstyle="round,pad=0.18", facecolor="white",
                                         edgecolor="none", alpha=0.85))
    if bursts:
        for i, (a, b) in enumerate(bursts, start=1):
            ax_load.text((a + b) / 2, 1.44, f"burst {i}", ha="center", va="top",
                         fontsize=7.8, color=fs.MUTED)
    ax_load.set_ylim(0, 1.48)
    ax_load.set_yticks([0, 0.5, 1.0, 1.5])
    ax_load.set_ylabel("Offered load\n(× link capacity)")

    # --- lifecycle ----------------------------------------------------------------
    starts = [float(r["time_s"]) for r in events]
    ends = starts[1:] + [t[-1]]
    states = [r["state"] for r in events]
    vms = [int(r["vms"]) for r in events]

    for a, b in bursts:
        ax_fsm.axvspan(a, b, color=fs.MUTED, alpha=0.13, lw=0, zorder=0)

    for a, b, state in zip(starts, ends, states):
        ax_fsm.broken_barh(
            [(a, b - a)],
            (BAND_LO, BAND_HI - BAND_LO),
            facecolors=fs.STATE_COLORS[state],
            edgecolors=fs.INK,
            linewidth=0.5,
        )
        if b - a > MIN_BAND_LABEL:
            ax_fsm.text((a + b) / 2, (BAND_LO + BAND_HI) / 2, state,
                        ha="center", va="center", fontsize=7.6,
                        color="white" if state in ("DORMANT", "TRIGGERED", "SCALING") else fs.INK)

    ax_fsm.step(starts + [t[-1]], vms + [vms[-1]], where="post", color=fs.INK, lw=1.4)
    ax_fsm.fill_between(starts + [t[-1]], vms + [vms[-1]], step="post", color=fs.INK, alpha=0.07)

    # Label only the first occurrence of each action: the later ones repeat it.
    # cold start and release change the VM count, so they point at the step line; a wake
    # does not, so it points at the state band instead.
    actions = (
        (600.0, 1.0, "cold start", (612.0, ACTION_Y)),
        (1295.0, BAND_LO, "wake", (1300.0, ACTION_Y)),
        (1530.0, 1.0, "release", (1580.0, ACTION_Y)),
    )
    for x, y, text, (tx, ty) in actions:
        ax_fsm.annotate(text, xy=(x, y), xytext=(tx, ty),
                        fontsize=7.8, color=fs.INK, ha="left", va="bottom",
                        bbox=dict(boxstyle="round,pad=0.12", facecolor="white",
                                  edgecolor="none", alpha=0.9),
                        arrowprops=dict(arrowstyle="-|>", lw=0.8, color=fs.INK,
                                        shrinkA=2, shrinkB=1))

    ax_fsm.set_ylim(0, 2.96)
    ax_fsm.set_yticks([0, 1, 2])
    ax_fsm.set_ylabel("Live VMs")
    ax_fsm.set_xlabel("Time (s)")
    ax_fsm.set_xlim(t[0], t[-1])

    handles = [
        Patch(facecolor="#FFFFFF", edgecolor=fs.INK, label="INACTIVE"),
        Patch(facecolor=fs.STATE_COLORS["SCALING"], edgecolor=fs.INK, label="SCALING / TRIGGERED"),
        Patch(facecolor=fs.STATE_COLORS["DORMANT"], edgecolor=fs.INK, label="DORMANT"),
        Patch(facecolor=fs.STATE_COLORS["RELEASING"], edgecolor=fs.INK, label="RELEASING"),
        Patch(facecolor=fs.COLD, alpha=0.30, label="over capacity"),
    ]
    fig.legend(handles=handles, loc="upper center", bbox_to_anchor=(0.555, 0.995), ncol=5,
               fontsize=8.4, handlelength=1.4, columnspacing=1.2, borderpad=0.3, frameon=False)

    fig.subplots_adjust(left=0.135, right=0.975, bottom=0.105, top=0.855, hspace=0.26)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", default="data")
    parser.add_argument("--out", default="output/lifecycle-timeline")
    parser.add_argument("--write-demo", action="store_true",
                        help="regenerate the synthetic CSVs before drawing")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()

    data_dir = Path(args.data_dir)
    if args.write_demo:
        demo_data.write_all(data_dir)

    trace_path = data_dir / "burst-trace.csv"
    events_path = data_dir / "lifecycle-events.csv"
    for path in (trace_path, events_path):
        if not path.exists():
            raise SystemExit(f"missing {path}; run with --write-demo first")

    draw(read_rows(trace_path), read_rows(events_path), args.out, args.width, args.height)


if __name__ == "__main__":
    main()
