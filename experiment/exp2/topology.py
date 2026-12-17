"""Landscape topology figure: two source regions sit on top, the destination band below.

The sketch this replaces is about 2:1, which leaves half of a page column empty.
The three regions are re-flowed into two bands: North America sits top-left,
Europe sits top-right and Asia-Pacific takes the band underneath, so the drawing fills a
landscape page in both directions instead of leaving a white strip beside it. The
page size matches the three result figures (6.4 x 4.8 in).

Run:  python topology.py          # writes output/topology.{png,pdf}
"""

from __future__ import annotations

import argparse
from pathlib import Path

import matplotlib

matplotlib.use("Agg")

import matplotlib.pyplot as plt
from matplotlib.patches import FancyArrowPatch, Rectangle

# Regions are plain white plates with a black border; the label names the zone.
# Colour is spent on one distinction only, storage vs proxy, so nothing competes.
REGION_FACE = "#FFFFFF"
REGION_EDGE = "#1A1A1A"
REGION_INK = "#1A1A1A"

# Storage and proxy are different roles, so they get different treatment: the
# store is a neutral grey plate (it holds the bytes, it does no work), the proxy
# stays white. Grey is the one fill that survives a grayscale print.
STORAGE_FACE = "#D9D9D9"
STORAGE_EDGE = "#4D4D4D"
STORAGE_INK = "#1F1F1F"
PROXY_FACE = "#FFFFFF"
PROXY_INK = "#1A1A1A"
INK = "#1A1A1A"

# A storage box stands for N co-located clients, drawn as a small stack of
# offset plates (one plate per client) instead of a single rectangle.
N_STORAGE_CLIENTS = 3
STACK_OFFSET = 0.012

# Everything is laid out in one unit square, so resizing the figure never
# disturbs the geometry. Region: (x0, y0, width, height).
REGIONS = {
    "North America": (0.015, 0.575, 0.470, 0.410),
    "Europe": (0.515, 0.575, 0.470, 0.410),
    "Asia-Pacific": (0.015, 0.015, 0.970, 0.530),
}

# Region titles sit top-left by default. The lower band parks its title in the
# bottom-left corner instead: the incoming diagonals run through its top strip
# and would strike through a longer label such as "Asia-Pacific".
TITLE_CORNER = {
    "Asia-Pacific": "bottom-left",
}

# Node boxes grouped by the region that owns them, so colouring a region colours
# its boxes too. Each entry: (x0, y0, width, height), two lines of text per box.
# The three lower-band proxies share one row and the left storage stack sits under
# the middle one.
NODES = {
    "North America": {
        "Storage\nSan Francisco": (0.043, 0.645, 0.188, 0.155),
        "Skyflow Proxy\nLos Angeles": (0.267, 0.645, 0.188, 0.155),
    },
    "Europe": {
        "Storage\nFrankfurt": (0.543, 0.645, 0.188, 0.155),
        "Skyflow Proxy\nFrankfurt": (0.767, 0.645, 0.188, 0.155),
    },
    "Asia-Pacific": {
        "Skyflow Proxy\nTokyo": (0.135, 0.375, 0.190, 0.110),
        "Skyflow Proxy\nSingapore": (0.405, 0.375, 0.190, 0.110),
        "Skyflow Proxy\nSeoul": (0.675, 0.375, 0.190, 0.110),
        "Storage\nSingapore": (0.280, 0.085, 0.190, 0.110),
        "Storage\nSydney": (0.510, 0.085, 0.190, 0.110),
    },
}

# Storage -> proxy inside one region: a plain line, the traffic never leaves.
# The region scopes the lookup because two regions can share a city name.
LOCAL_LINKS = [
    ("North America", "Storage\nSan Francisco", "Skyflow Proxy\nLos Angeles"),
    ("Europe", "Storage\nFrankfurt", "Skyflow Proxy\nFrankfurt"),
]

# Cross-region traffic: (tail, head, curvature). Every source proxy reaches every
# lower-band proxy, so the fan out of each source crosses the fan out of the other
# in the empty band between the rows, just above the lower border. The curvature
# only separates the strands; it does not change which node reaches which.
CROSS_LINKS = [
    ((0.300, 0.645), (0.185, 0.485), 0.0),    # Proxy Los Angeles -> Proxy Tokyo
    ((0.330, 0.645), (0.450, 0.485), -0.06),  # Proxy Los Angeles -> Proxy Singapore
    ((0.360, 0.645), (0.715, 0.485), -0.10),  # Proxy Los Angeles -> Proxy Seoul
    ((0.800, 0.645), (0.290, 0.485), 0.10),   # Proxy Frankfurt -> Proxy Tokyo
    ((0.830, 0.645), (0.550, 0.485), 0.06),   # Proxy Frankfurt -> Proxy Singapore
    ((0.860, 0.645), (0.815, 0.485), 0.0),    # Proxy Frankfurt -> Proxy Seoul
    # Lower band: every proxy reaches both storage sites.
    ((0.230, 0.375), (0.375, 0.195), 0.08),   # Tokyo -> Singapore
    ((0.230, 0.375), (0.605, 0.195), -0.16),  # Tokyo -> Sydney
    ((0.500, 0.375), (0.375, 0.195), -0.10),  # Singapore -> Singapore
    ((0.500, 0.375), (0.605, 0.195), 0.10),   # Singapore -> Sydney
    ((0.770, 0.375), (0.375, 0.195), -0.16),  # Seoul -> Singapore
    ((0.770, 0.375), (0.605, 0.195), 0.08),   # Seoul -> Sydney
]


def draw(font_size: int, width: float, height: float, out: str) -> None:
    fig = plt.figure(figsize=(width, height))
    ax = fig.add_axes([0, 0, 1, 1])
    ax.set_xlim(0, 1)
    ax.set_ylim(0, 1)
    # "auto" instead of "equal": the layout is expressed in one unit square, and
    # on a landscape page it stretches with the page rather than shrinking to a
    # centred square with dead bands left and right.
    ax.set_aspect("auto")
    ax.axis("off")

    for title, (x0, y0, w, h) in REGIONS.items():
        ax.add_patch(
            Rectangle(
                (x0, y0), w, h,
                facecolor=REGION_FACE, edgecolor=REGION_EDGE,
                linewidth=1.0, zorder=0,
            )
        )
        # Top-left corner of the box by default, or bottom-left where set: the
        # diagonals run through the top strip of the lower region and would
        # strike through a label placed there.
        if TITLE_CORNER.get(title) == "bottom-left":
            tx, ty = x0 + 0.028, y0 + 0.040
        else:
            tx, ty = x0 + 0.028, y0 + h - 0.040
        ax.text(
            tx, ty, title,
            ha="left", va="center", fontsize=font_size + 2,
            color=REGION_INK, fontweight="bold", zorder=5,
        )

    for boxes in NODES.values():
        for label, (x0, y0, w, h) in boxes.items():
            storage = label.startswith("Storage")
            if storage:
                # Draw a stack of offset plates, back to front, so the group
                # reads as several distinct clients rather than one box.
                for i in range(N_STORAGE_CLIENTS):
                    off = (N_STORAGE_CLIENTS - 1 - i) * STACK_OFFSET
                    ax.add_patch(
                        Rectangle(
                            (x0 + off, y0 + off), w, h,
                            facecolor=STORAGE_FACE, edgecolor=STORAGE_EDGE,
                            linewidth=1.3, zorder=3 + i,
                        )
                    )
                # Label sits on the top (front) plate.
                ax.text(
                    x0 + w / 2, y0 + h / 2, label,
                    ha="center", va="center", fontsize=font_size - 2,
                    color=STORAGE_INK, linespacing=1.9,
                    zorder=3 + N_STORAGE_CLIENTS,
                )
            else:
                ax.add_patch(
                    Rectangle(
                        (x0, y0), w, h,
                        facecolor=PROXY_FACE, edgecolor=REGION_EDGE,
                        linewidth=1.3, zorder=3,
                    )
                )
                ax.text(
                    x0 + w / 2, y0 + h / 2, label,
                    ha="center", va="center", fontsize=font_size - 2,
                    color=PROXY_INK, linespacing=1.9, zorder=4,
                )

    for region, src, dst in LOCAL_LINKS:
        sx, sy, sw, sh = NODES[region][src]
        dx, _, _, dh = NODES[region][dst]
        y = sy + sh / 2
        ax.plot([sx + sw, dx], [y, sy + dh / 2], color=INK, linewidth=1.0, zorder=2)

    for tail, head, rad in CROSS_LINKS:
        ax.add_patch(
            FancyArrowPatch(
                tail, head,
                connectionstyle=f"arc3,rad={rad}",
                arrowstyle="-|>", mutation_scale=font_size,
                linewidth=1.1, color=INK, shrinkA=0, shrinkB=0,
                zorder=3 + N_STORAGE_CLIENTS + 1,
            )
        )

    out_path = Path(out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    fig.savefig(out_path.with_suffix(".png"), dpi=300)
    fig.savefig(out_path.with_suffix(".pdf"))
    plt.close(fig)
    print(f"wrote {out_path.with_suffix('.png')} and {out_path.with_suffix('.pdf')}")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    # Same page size as the three result figures, so all four panels in the
    # paper share one frame size. The label size is scaled with the canvas
    # (13 pt at 6.4 in) to keep the same text-to-page ratio.
    parser.add_argument("--font-size", type=int, default=11, help="node label size in points")
    parser.add_argument("--width", type=float, default=6.4, help="canvas width in inches")
    parser.add_argument("--height", type=float, default=4.8, help="canvas height in inches")
    parser.add_argument("--out", default="output/topology", help="output path without extension")
    args = parser.parse_args()
    draw(args.font_size, args.width, args.height, args.out)


if __name__ == "__main__":
    main()
