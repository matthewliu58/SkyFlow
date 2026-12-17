# Experiment 2: topology figure and the section 6.2 result figures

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

## One page size for all four figures

All four figures are landscape, 6.4 x 4.8 in (`--width`, `--height`), so the
paper can put any of them on the same column width and they share one baseline.

For the topology this means the sketch is re-flowed rather than padded. It is
roughly 2:1 on paper, and padding that onto a wider page would only move the
empty space inside the figure, so instead two source regions share the top band
and Europe takes the bottom band — the drawing fills the page in both directions.

Everything is placed in one unit square (`REGIONS`, `NODES`, `CROSS_LINKS`) and
the axes uses `aspect="auto"`, so the canvas size stretches the layout with the
page instead of shrinking it to a centred square with dead bands left and right:
`--width 4 --height 3` and `--width 8 --height 6` produce the same drawing at
different resolutions. 11 pt labels keep the text-to-page ratio at 6.4 in.

## Result figures (section 6.2)

Three scripts, one per claim, all comparing the same three configurations.

The two "baselines" are not competing systems: each one is the composite edge
weight `W_e = w_R Q_e + V_R p_e` with a single term removed. `Throughput-Optimal`
drops the price term (it keeps `w_R Q_e`), `Cost-Optimal` drops the queue term,
and `SkyFlow` keeps both. Figures 1 and 2 therefore double as the ablation of
`W_e`: one point/column per term removed, plus the full setting. The legend and
the x axis say so (`− price term`, `− queue term`); the CSV keys keep the older
names so the harness contract does not move, and `CONFIG_LABELS` in
`figure_style.py` is the single place that maps one to the other.

| Script | Output | Figure | Question it answers |
| --- | --- | --- | --- |
| `throughput_cost.py` | `output/throughput-cost.{png,pdf}` | Fig. 1 | One vertical strip per (transfer pair, configuration) at that path's fixed unit price: x = cost per GB, y = throughput of each task. Colour = configuration, marker shape = pair (◇ = Europe→Asia-Pacific, △ = North America→Asia-Pacific; the filled pentagons in the legend are colour keys only). A dashed grey curve traces the efficiency edge just outside the markers: a guide to the eye for which corner of the cost-throughput plane the data occupies. Does SkyFlow keep the throughput of the price-less setting at close to the cost of the queue-less one? |
| `stability.py` | `output/stability.{png,pdf}` | Fig. 2 | One axes, two boxes per configuration: solid = queue-backlog variance (the effect), hatched = node-bandwidth variance (the control that rules out a calmer network). Both are Gbps², so they share one axis instead of two panels. Columns run full weight first, then the two single-term removals. |
| `fairness_throughput.py` | `output/fairness-throughput.{png,pdf}` | Fig. 3 | SkyFlow only, dual axis over the increasing input-load tiers: Jain in red (solid, circles, left) against aggregated throughput in black (dashed, squares, right); only the curves are coloured, axis labels stay black. The figure is not a comparison — colour encodes the quantity here, since there is only one scheme |

`figure_style.py` holds the shared palette, so a configuration keeps one colour
and one marker across all three figures (green = price term removed, sky blue =
queue term removed, vermillion = both terms kept), and it also owns the neutral ramp
everything else uses: `INK` for text and frames, `GRID`/`DIVIDER` for structure
lines, `BAND` for the load-tier shading, and `BOX_ALPHA` so a large filled box
and a single marker carry the same apparent weight. The three config hues are
taken from the Okabe-Ito set: they stay distinguishable under the common forms
of colour-vision deficiency, and in a grayscale print the marker shape becomes
the second key. The topology figure does not
import it: it encodes storage-vs-proxy, not configurations, so it stays
grey/white.

Fig. 1 keeps the x coordinate fixed within a pair/configuration: the forwarding
cost per GB is the unit price of the path the configuration chose, not something
measured per task, so every task of that group sits at the same x. Only the
throughput a task achieves varies, which is the vertical spread of the faint dots;
the large marker is their mean and the whisker their standard deviation. The
horizontal jitter is cosmetic — it separates overlapping dots and must not be
read as price variance. Colour carries the configuration, marker shape the pair.

Fig. 1 also sketches the efficiency edge of the cloud as a dashed neutral curve
(`pareto_front` picks the outermost markers, `edge_curve` smooths them and holds
the line a fixed distance outside). It is a guide to the eye, and three choices
keep it reading as one:

- It is drawn *past* the markers, not through them, and it crosses no whisker, so
  it marks the corner the data occupies without claiming that one marker
  dominates another.
- It is grey and dashed, not a fourth colour, so it stays structure rather than a
  series that needs to be identified in the legend.
- It is derived from the drawn means (`pareto_front`), so re-rendering cannot
  leave the curve pointing at a marker that has moved.

Fig. 1 is drawn at 6.4 x 4.8 in (`--width`, `--height`) and saved without
`bbox_inches="tight"`: a tight crop would trim unequal margins off the four sides
and the page would no longer be the size the other three figures share. The
margins are sized to the y-axis label and the last x tick only, so the plot takes
the rest of the width.

Every script is data-driven and can emit a synthetic CSV with the same schema,
which is how `data/` is populated today. The numbers in the synthetic data
encode the expected claim; they are placeholders for the measured runs.

```bash
cd experiment/exp2

# Synthetic data (repeatable: the seed is fixed)
.venv/bin/python throughput_cost.py --write-demo data/throughput-cost.csv
.venv/bin/python stability.py --write-demo data/stability.csv
.venv/bin/python fairness_throughput.py --write-demo data/fairness-throughput.csv

# Render from CSV
.venv/bin/python throughput_cost.py --data data/throughput-cost.csv
.venv/bin/python stability.py --data data/stability.csv
.venv/bin/python fairness_throughput.py --data data/fairness-throughput.csv
```

### CSV schemas

| Script | Columns |
| --- | --- |
| `throughput_cost.py` | `link,config,task_id,task_size_gb,cost_per_gb_usd,throughput_gbps` (one row per task; `link` is also the panel key, listed in `LINKS`/`LINK_LABELS`) |
| `stability.py` | `config,metric,value`, with `metric` = `queue_variance` or `bandwidth_variance`; the value unit is Gbps² |
| `fairness_throughput.py` | `scheme,tier,time_s,jain,throughput_gbps`, with `tier` = 30/50/70/90 (percent of offered load) |

### Caption facts

Each script prints the numbers the caption has to quote, so they cannot drift
apart from the data:

| Script | Printed |
| --- | --- |
| `throughput_cost.py` | that the unit price per pair/configuration comes from the path (not from task variance), dot = one task, whisker = SD of throughput, and that the dashed curve is a guide to the eye rather than a fit |
| `stability.py` | run duration, sampling interval, variance window, samples per box (`--duration`, `--interval`, `--window`, `--runs`) and what solid vs hatched means; add `--logy` if the variances span decades |
| `fairness_throughput.py` | tier length (`--tier-seconds`) and the line key (solid red = Jain on the left axis, dashed black = throughput on the right) |

## Layout

```text
experiment/exp2/
├── topology.py             # topology figure, no external data
├── throughput_cost.py      # Fig. 1: throughput vs cost per GB
├── stability.py            # Fig. 2: queue and bandwidth variance box plots
├── fairness_throughput.py  # Fig. 3: Jain vs throughput over load tiers
├── figure_style.py         # shared palette for the three result figures
├── data/                   # synthetic CSVs matching the harness schema
├── output/                 # generated PNG + PDF (committed)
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

# Landscape canvas, size in inches
.venv/bin/python topology.py --width 5 --height 3.75 --font-size 10
```

| Option | Default | Meaning |
| --- | --- | --- |
| `--width`, `--height` | `6.4`, `4.8` | Canvas size in inches; the PDF page is exactly `width x height` |
| `--font-size` | `11` | Node label size in points; region titles use `font_size + 2` |
| `--out` | `output/topology` | Output path without extension; both `.png` and `.pdf` are written |

## Editing the geometry

All coordinates are fractions of the canvas, origin bottom-left:

- `REGIONS` — `(x0, y0, width, height)` of each region rectangle
- `NODES` — same tuple per node box; `LOCAL_LINKS` draws the storage → proxy line inside a region
- `CROSS_LINKS` — `(tail, head, curvature)` per arrow; the curvature goes straight into `connectionstyle="arc3"`, so `0` is a straight line and larger magnitudes bend harder

## Notes

- The three lower-band (Asia-Pacific) proxies sit in one row and the left storage stack
  sits under the middle one, so the lower side is three curves converging from a
  symmetric fan instead of one long diagonal.
- Region titles sit in the top-left corner except the lower band, which parks
  its title in the bottom-left corner because the two diagonals run through the
  top strip of the lower region and would strike through a longer label.
- The two cross-region diagonals meet in the empty band between the rows, just
  above the lower-band border, which is why the crossing stays legible instead of
  being buried inside a box.
- The figure has no data dependency, so it renders identically on any machine;
  the PNG and PDF are tracked so reviewers can read the figure without running
  anything.
