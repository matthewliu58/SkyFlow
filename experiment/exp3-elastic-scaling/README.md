# exp3 — jitter absorption through elastic scaling

One figure for the scaling part of the evaluation: the slow loop sees the queue
volatility signal (CBV) cross its threshold, adds 10% capacity once, and the
proxy egress jitter and the backlog oscillation both drop afterwards.

| Script | Output | Question it answers |
| --- | --- | --- |
| `elastic_scaling.py` | `output/elastic-scaling.{png,pdf}` | Does CBV actually predict the instability, and does one scale-out step absorb it without over-provisioning? |

## The two panels

**(a) proxy egress.** Egress bandwidth of every proxy on one timeline. Before
the scale-out the traces are wide; after it they are visibly quieter at a
slightly higher level — the extra capacity is damping the bursts, and the
quietness is not just less traffic.

**(b) the two queues per node.** The pair the control actually reads:

* backlog `Q(t)` — Eq. 2 in the paper, solid, left axis (GB). The fast loop uses
  it for path selection and rate allocation, so it reacts within a slot;
* volatility queue `Z(t)` (= CBV) — Eq. 5, dashed, right axis. The slow loop
  compares it against a threshold, because provisioning takes tens of seconds
  and must react to sustained volatility rather than to a single sample.

The reading the figure has to support: CBV crosses its threshold at the
scale-out epoch, the backlog only dips once the capacity arrives, and both the
bandwidth jitter and the backlog rings shrink in the shaded post-scaling window.
The shaded region therefore starts exactly at the epoch marker, not at a
hand-picked split.

## Layout

The legend is one column on the far right, inside the canvas: node colours
first, then the encodings both panels share. It is anchored to the right edge of
the page rather than to the axes, so the column uses the last strip of width and
leaves no dead space beside it — which is also why the page is a wide strip
(10.0 x 2.7 in) and not square: a square page only fits two panels plus a legend
column by squeezing the panels into tall slivers, exactly what a time series does
not want. The panels come out roughly 1.4:1, so the timeline reads left to right.
The canvas is saved without `bbox_inches="tight"`, so the reserved column stays
reserved.

## Data

Long CSV, one row per proxy per sample:

| Column | Meaning |
| --- | --- |
| `time_s` | seconds since the run started |
| `proxy` | node name (the three in the topology figure) |
| `egress_gbps` | egress bandwidth of that proxy |
| `backlog_gb` | its queue backlog `Q(t)` |
| `cbv` | its volatility queue `Z(t)`, in the unit the threshold is quoted in |

The scale-out epoch is *detected* from the data: the first sample where any
proxy's CBV reaches `--threshold`. A real trace therefore needs no extra event
column, and the marker can never disagree with the curve it marks.

`data/elastic-scaling.csv` is synthetic, generated with a fixed seed. The
numbers encode the expected claim and are placeholders for the measured runs;
the schema is the contract the harness has to produce.

```bash
cd experiment/exp3-elastic-scaling

python3 -m venv .venv
.venv/bin/pip install -r requirements.txt

# Synthetic data (repeatable: the seed is fixed)
.venv/bin/python elastic_scaling.py --write-demo data/elastic-scaling.csv

# Render from CSV
.venv/bin/python elastic_scaling.py --data data/elastic-scaling.csv
```

| Option | Default | Meaning |
| --- | --- | --- |
| `--data` | — | CSV above; required unless `--write-demo` is given |
| `--out` | `output/elastic-scaling` | Output path without extension; both `.png` and `.pdf` are written |
| `--threshold` | `1.0` | CBV value that fires the slow loop; also where the epoch marker goes |
| `--width`, `--height` | `10.0`, `2.7` | Canvas size in inches; the legend column is anchored to the right edge |
| `--seed` | `11` | Demo-data seed |
| `--write-demo` | — | Emit a synthetic CSV instead of plotting |

## Caption facts

The script prints what the caption has to quote, so the text cannot drift from
the data: run duration, sample interval, the CBV threshold and the epoch it was
crossed at, the capacity step, and the key (solid = backlog, dashed = CBV,
shaded = post-scaling window).

## Layout

```text
experiment/exp3-elastic-scaling/
├── elastic_scaling.py   # the figure: demo data, load, draw
├── figure_style.py      # shared neutral ramp and save helper
├── data/                # synthetic CSV matching the harness schema
├── output/              # generated PNG + PDF (committed)
├── requirements.txt
└── README.md
```
