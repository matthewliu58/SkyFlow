#!/usr/bin/env python3
"""Four burst shapes, one per panel in a 2x2 grid, each with its own time axis.

    python spike_interval_definition.py
"""

from __future__ import annotations

import argparse

import numpy as np
import matplotlib.pyplot as plt

import figure_style as fs

SHORT_TRIGGERS = (110.0, 240.0, 410.0)
LONG_TRIGGERS = (240.0, 320.0, 400.0, 480.0)
SMALL_BIG_TRIGGERS = (100.0, 170.0, 380.0)
BIG_SMALL_TRIGGERS = (150.0, 350.0, 420.0, 490.0)
PLATEAU_CENTER = 390.0

# One hue carries the measurement (burst window + interval ruler), the load itself stays
# neutral. Giving each panel its own colour would suggest the four shapes are categories
# of something, which they are not - they are four instances of the same quantity.
TRACE = fs.INK
RULER = fs.COLD


def _gauss(t, center, width):
    return np.exp(-0.5 * ((t - center) / width) ** 2)


def _traffic(rng, t, centers, widths, heights, plateau=False):
    base = 0.45 + 0.012 * np.sin(t / 90) + 0.006 * rng.normal(size=t.size)
    trace = base.copy()
    if plateau:
        trace += 0.72 * np.exp(-((t - PLATEAU_CENTER) / 130) ** 6)
        heights = (0.06,) * len(centers)
        widths = (10,) * len(centers)
    for center, w, h in zip(centers, widths, heights):
        trace += h * _gauss(t, center, w)
    return trace + 0.005 * rng.normal(size=t.size)


def _draw_case(ax, t, trace, triggers, burst_span):
    lo, hi = burst_span
    # The burst window is delimited by two faint red guides rather than a filled band: a
    # tint under a 0.7 pt black curve greys the curve out, while bare guides keep the
    # load line black and still group the four panels.
    for edge in (lo, hi):
        ax.axvline(edge, color=RULER, lw=1.5, ls=(0, (4, 3)), alpha=0.55, zorder=0)
    ax.plot(t, trace, color=TRACE, lw=0.7, zorder=2)

    y = 1.38
    # Interval ruler above the trace: the span line with end caps delimits one burst,
    # the small ticks mark the individual spike detections. Keeping the ruler clear of
    # the trace avoids the heavy markers sitting on top of the curve.
    ax.plot([lo, hi], [y, y], color=RULER, lw=1.1, zorder=3)
    ax.plot([lo, lo], [y - 0.05, y + 0.05], color=RULER, lw=1.1, zorder=3)
    ax.plot([hi, hi], [y - 0.05, y + 0.05], color=RULER, lw=1.1, zorder=3)
    for c in triggers:
        ax.plot([c, c], [y - 0.022, y + 0.022], color=RULER, lw=0.8, zorder=3)
    ax.text((lo + hi) / 2, y + 0.06, "one burst",
            ha="center", va="bottom", fontsize=9, color=RULER)

    fs.full_frame(ax)
    ax.set_ylim(0.1, 1.62)
    ax.set_xlim(0, t[-1])
    ax.tick_params(labelsize=9)
    ax.grid(axis="y", zorder=0)


def draw_definition(out: str, width: float, height: float) -> None:
    fs.apply_style()
    fig, axes = plt.subplots(2, 2, figsize=(width, height))

    rng = np.random.default_rng(7)
    t_short = np.linspace(0, 560, 700)
    t_long = np.linspace(0, 700, 850)
    t_small_big = np.linspace(0, 600, 750)
    t_big_small = np.linspace(0, 600, 750)

    short = _traffic(rng, t_short, SHORT_TRIGGERS, (12, 14, 12), (0.80, 0.82, 0.78))
    long = _traffic(rng, t_long, LONG_TRIGGERS, (), (), plateau=True)
    small_big = _traffic(rng, t_small_big, SMALL_BIG_TRIGGERS, (10, 10, 32),
                         (0.16, 0.19, 0.78))
    big_small = _traffic(rng, t_big_small, BIG_SMALL_TRIGGERS, (32, 10, 10, 10),
                         (0.78, 0.16, 0.19, 0.15))

    _draw_case(axes[0, 0], t_short, short, SHORT_TRIGGERS,
               (SHORT_TRIGGERS[0] - 12, SHORT_TRIGGERS[-1] + 12))
    _draw_case(axes[0, 1], t_long, long, LONG_TRIGGERS,
               (LONG_TRIGGERS[0] - 18, LONG_TRIGGERS[-1] + 18))
    _draw_case(axes[1, 0], t_small_big, small_big, SMALL_BIG_TRIGGERS,
               (SMALL_BIG_TRIGGERS[0] - 12, SMALL_BIG_TRIGGERS[-1] + 25))
    _draw_case(axes[1, 1], t_big_small, big_small, BIG_SMALL_TRIGGERS,
               (BIG_SMALL_TRIGGERS[0] - 25, BIG_SMALL_TRIGGERS[-1] + 12))

    for i, ax in enumerate(axes.flat):
        ax.set_title(f"Case {i + 1}", fontsize=10, loc="center")
    for ax in axes[1, :]:
        ax.set_xlabel("Time (s)", fontsize=10)
    for ax in axes[:, 0]:
        ax.set_ylabel("Offered load", fontsize=10)

    fig.subplots_adjust(left=0.09, right=0.98, bottom=0.11, top=0.92,
                        wspace=0.22, hspace=0.32)
    fs.save(fig, out)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", default="output/fig1a-spike-interval-definition")
    parser.add_argument("--width", type=float, default=6.4)
    parser.add_argument("--height", type=float, default=4.8)
    args = parser.parse_args()
    draw_definition(args.out, args.width, args.height)


if __name__ == "__main__":
    main()
