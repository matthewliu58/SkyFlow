"""Shared palette and helpers for the 6.2 result figures.

Three figures compare the same three routing configurations (throughput-cost
scatter, stability box plots, fairness vs throughput). The colour that stands
for a configuration has to be identical across them, otherwise a reader learns
the mapping three times and still gets confused. Keeping the palette in one
module makes that a property of the code instead of a thing to remember.

topology.py deliberately does not import this: the topology figure encodes
storage-vs-proxy, not configurations, so it has its own (grey/white) scheme.
"""

from __future__ import annotations

from pathlib import Path

import matplotlib

matplotlib.use("Agg")

import matplotlib.pyplot as plt

# The three configurations, weakest-to-strongest in the order they are quoted
# in the text. SkyFlow last so it is drawn on top when curves overlap.
CONFIGS = ["Throughput-Optimal", "Cost-Optimal", "SkyFlow"]

# Okabe-Ito hues: three colours that stay apart under the common forms of
# colour-vision deficiency and, unlike the previous seaborn trio, put no two
# configurations in neighbouring hues. SkyFlow keeps the warm vermillion so it
# still reads as "ours" next to the two cooler baselines, and the marker shapes
# stay unique so a grayscale print loses no information.
CONFIG_COLORS = {
    "Throughput-Optimal": "#009E73",  # bluish green, − price term
    "Cost-Optimal": "#56B4E9",  # sky blue, − queue term
    "SkyFlow": "#D55E00",  # vermillion, full $W_e$
}

# Marker shapes survive a grayscale print where hues collapse, so every figure
# that puts configurations side by side also varies the marker.
CONFIG_MARKERS = {"Throughput-Optimal": "s", "Cost-Optimal": "^", "SkyFlow": "o"}

# Display names. The two baselines are not competing systems: each one is the
# ablation of a single term of the composite weight W_e = w_R Q_e + V_R p_e that
# the routing controller minimises over. Naming them after the term they drop
# lets the throughput-cost figure carry the ablation of W_e itself, instead of
# leaving the reader to be told the same thing again in a separate section.
# The CSV keys stay as they are, so the harness contract does not move.
CONFIG_LABELS = {
    "SkyFlow": "SkyFlow (full $W_e$)",
    "Throughput-Optimal": "− price term",
    "Cost-Optimal": "− queue term",
}

INK = "#1A1A1A"
GRID = "#BBBBBB"
MUTED = "#6E6E6E"
# Neutrals for the things that are structure rather than data: the tier bands in
# the fairness figure and the lines that separate them. They are deliberately
# close to the grid grey and far from any of the three configuration colours, so
# the background never competes with a series.
BAND = "#F7F7F7"
DIVIDER = "#9A9A9A"
# Large filled areas (box plots) hold much more colour than a marker does, so
# they are drawn at reduced opacity to keep the same apparent weight as the
# markers in the throughput-cost figure. The hatched control box sits lower
# still, because the hatch already carries information.
BOX_ALPHA = {"solid": 0.60, "hatched": 0.34}
DPI = 300


def apply_style() -> None:
    """One look for all three figures: full frame, dotted grid, bold axis labels."""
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
            # Type 3 font embedding is kept on purpose: it preserves the text
            # rendering exactly, and the paper PDFs are the only consumer.
        }
    )


def full_frame(ax) -> None:
    """All four spines visible and black, matching the exp1 figure template."""
    for side in ("top", "right", "bottom", "left"):
        ax.spines[side].set_visible(True)
        ax.spines[side].set_linewidth(0.9)
        ax.spines[side].set_color(INK)


def save(fig, out: str, tight: bool = True) -> None:
    """Write PNG (300 dpi) and PDF next to each other, then close the figure.

    ``tight=False`` keeps the canvas exactly the size given to ``figsize``,
    which is what a square figure needs: a tight crop would shave unequal
    margins off the two axes and the page would stop being square.
    """
    path = Path(out)
    path.parent.mkdir(parents=True, exist_ok=True)
    for ext in ("png", "pdf"):
        target = path.with_suffix("." + ext)
        fig.savefig(target, dpi=DPI, bbox_inches="tight" if tight else None)
        print(f"wrote {target}")
    plt.close(fig)
