"""Palette and helpers for the exp3 figure.

Same neutral ramp as ``exp2/figure_style.py`` (``INK`` for text and frames,
``GRID``/``MUTED``/``DIVIDER`` for structure) so a figure from either directory
looks like it came from the same paper. The three node colours are the same
blue-orange-red trio exp2 uses for its configurations: here they label proxies,
which is why this module does not re-export the configuration mapping.

Kept local on purpose. Each experiment directory stays self-contained (own
``requirements.txt``, own ``.venv``), so running this figure never depends on the
layout of the other one.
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
DPI = 300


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


def save(fig, out: str, tight: bool = True) -> None:
    """Write PNG (300 dpi) and PDF next to each other, then close the figure.

    ``tight=False`` keeps the canvas exactly the size given to ``figsize``,
    which is what this figure needs: the legend column sits at a fixed fraction
    of the page width, and a tight crop would resize the canvas around it.
    """
    path = Path(out)
    path.parent.mkdir(parents=True, exist_ok=True)
    for ext in ("png", "pdf"):
        target = path.with_suffix("." + ext)
        fig.savefig(target, dpi=DPI, bbox_inches="tight" if tight else None)
        print(f"wrote {target}")
    plt.close(fig)
