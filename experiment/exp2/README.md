# Experiment 2: cross-region topology figure

Paper figure for the SkyFlow topology. Two source regions each hold a storage
bucket and a proxy; Europe holds two proxies and the bucket that receives the
merged traffic:

| Region | Nodes |
| --- | --- |
| North America | `Storage Beauharnois` → `Proxy Beauharnois` |
| Asia | `Storage Singapore` → `Proxy Singapore` |
| Europe | `Proxy London`, `Proxy Milan`, `Proxy Frankfurt` → `Storage Warsaw` |

Every source proxy reaches every Europe proxy, and all three Europe proxies
write to Warsaw.

## Colour encoding

One distinction is encoded, and only one:

| Element | Encoding |
| --- | --- |
| Region plate | White fill, black border, black bold label. The label names the zone; the plate only groups the boxes that belong to it |
| Storage vs proxy | Storage is a neutral grey plate `#D9D9D9`; proxies stay white |

Regions are deliberately not colour-coded: three hues would compete with the
storage/proxy distinction, and they collapse into three similar greys in a
grayscale print anyway. The grey fill is the one encoding that survives that
conversion, so the figure reads the same in colour and in black and white.

## Why the canvas is square

The hand-drawn sketch is roughly 2:1, which leaves half a page column empty and
looks lopsided next to a text block. Three ways out, and why only one is used:

| Approach | Effect |
| --- | --- |
| Pad the 2:1 drawing onto a square canvas | The page is square but the diagram still occupies a thin horizontal strip; the whiteness just moves inside the figure |
| Scale the drawing non-uniformly | Boxes become rectangles with different aspect ratios and the text stretches |
| **Re-flow into two bands** (used here) | Two source regions share the top band, Europe takes the bottom band; the flow is still left-to-right plus top-to-bottom, and the canvas is square without any padding |

Because everything is placed in one unit square (`REGIONS`, `NODES`,
`CROSS_LINKS`), the figure size only controls the output size, never the
geometry: `--size 6.4` and `--size 9` produce the same layout at different
resolutions.

## Layout

```text
experiment/exp2/
├── topology.py        # draws the figure, no external data
├── output/            # generated PNG + PDF (committed)
├── requirements.txt
└── README.md
```

## Run

```bash
cd experiment/exp2
python3 -m venv .venv
.venv/bin/pip install -r requirements.txt

# Writes output/topology.png (300 dpi) and output/topology.pdf
.venv/bin/python topology.py

# Square canvas, edge length in inches
.venv/bin/python topology.py --size 4.5 --font-size 10
```

| Option | Default | Meaning |
| --- | --- | --- |
| `--size` | `6.4` | Edge length of the square canvas in inches; the PDF page is exactly `size x size` |
| `--font-size` | `13` | Node label size in points; region titles use `font_size + 2` |
| `--out` | `output/topology` | Output path without extension; both `.png` and `.pdf` are written |

## Editing the geometry

All coordinates are fractions of the canvas, origin bottom-left:

- `REGIONS` — `(x0, y0, width, height)` of each region rectangle
- `NODES` — same tuple per node box; `LOCAL_LINKS` draws the storage → proxy line inside a region
- `CROSS_LINKS` — `(tail, head, curvature)` per arrow; the curvature goes straight into `connectionstyle="arc3"`, so `0` is a straight line and larger magnitudes bend harder

## Notes

- The three Europe proxies sit in one row and Warsaw sits under the middle one,
  so the Europe side is three curves converging from a symmetric fan instead of
  one long diagonal.
- The region titles sit in the top-left corner rather than centred, because the
  two diagonals run through the top strip of the lower region and would strike
  through a centred label.
- The two cross-region diagonals meet in the empty band between the rows, just
  above the Europe border, which is why the crossing stays legible instead of
  being buried inside a box.
- The figure has no data dependency, so it renders identically on any machine;
  the PNG and PDF are tracked so reviewers can read the figure without running
  anything.
