"""Palette and helpers for the exp4 figures.

Same neutral ramp as ``exp2/figure_style.py`` and ``exp3-elastic-scaling/figure_style.py``
(``INK`` for text and frames, ``GRID``/``MUTED``/``DIVIDER`` for structure) so the four
figures of this experiment look like they came from the same paper as the earlier ones.

Kept local on purpose: each experiment directory stays self-contained (own
``requirements.txt``, own ``.venv``), so rendering these figures never depends on the
layout of another experiment.

The accent trio is the one the paper already uses for configurations
(blue #4C72B0, orange #DD8452, red #C44E52). Here it labels *strategies*:
cold start (red), dormant reuse (blue) and static over-provision (grey).
"""

from __future__ import annotations

from pathlib import Path

import matplotlib

matplotlib.use("Agg")

import matplotlib.pyplot as plt

INK = "#1A1A1A"
GRID = "#BBBBBB"
MUTED = "#6E6E6E"
DIVIDER = "#9A9A9A"
SHADE = "#F0F0F0"
DPI = 300

# Strategy colours. Blue is dormant reuse, red is what a figure compares against
# (cold start in Fig. 2-3, static over-provision in Fig. 4). Fig. 4 draws its own sweep
# in pure black so the red star is the only coloured mark on the page.
COLD = "#C44E52"
DORMANT = "#4C72B0"
STATIC = COLD
SWEEP = "#000000"

# Lifecycle states use the same language: orange while a VM is being brought up or
# serving, blue while it is parked, grey while it is about to be released.
STATE_COLORS = {
    "INACTIVE": "#FFFFFF",
    "SCALING": "#DD8452",
    "TRIGGERED": "#DD8452",
    "DORMANT": DORMANT,
    "RELEASING": DIVIDER,
}

# React-latency phases: request resources -> prepare environment (copy files) ->
# compute route (Envoy registration) -> usable (first task forwarded).
# A started VM can serve immediately, so there is no separate "start" phase.
# Cold start keeps a dedicated colour for ``prepare``, the phase dormant reuse skips.
PHASES = ("request", "prepare", "route", "usable")
PHASE_COLORS = {
    "request": "#C44E52",
    "prepare": "#DD8452",
    "route": "#64B5CD",
    "usable": "#4C72B0",
}


def apply_style() -> None:
    """Full frame, dotted grid, bold axis labels."""
    plt.rcParams.update(
        {
            "font.size": 11,
            "axes.labelsize": 12,
            "axes.labelweight": "bold",
            "axes.linewidth": 0.9,
            "axes.edgecolor": INK,
            "axes.titlesize": 12.5,
            "xtick.labelsize": 10.5,
            "ytick.labelsize": 10.5,
            "xtick.color": INK,
            "ytick.color": INK,
            "legend.fontsize": 10,
            "legend.frameon": True,
            "legend.edgecolor": "black",
            "grid.color": GRID,
            "grid.linestyle": ":",
            "grid.linewidth": 0.6,
        }
    )


def full_frame(ax) -> None:
    """All four spines visible and black."""
    for side in ("top", "right", "bottom", "left"):
        ax.spines[side].set_visible(True)
        ax.spines[side].set_linewidth(0.9)
        ax.spines[side].set_color(INK)


def save(fig, out: str, tight: bool = False) -> None:
    """Write PNG (300 dpi) and PDF next to each other, then close the figure.

    ``tight=False`` keeps the canvas exactly the size given to ``figsize``. All four
    exp4 figures share one page size (6.4 x 4.8 in), so the page must not be cropped
    around the axes.
    """
    path = Path(out)
    path.parent.mkdir(parents=True, exist_ok=True)
    for ext in ("png", "pdf"):
        target = path.with_suffix("." + ext)
        fig.savefig(target, dpi=DPI, bbox_inches="tight" if tight else None)
        print(f"wrote {target}")
    plt.close(fig)
