# Experiment 1: throughput comparison

Paper figures for the SkyFlow evaluation. The scripts are data-driven: measurements
go into a long-format CSV, the script only draws. Nothing here knows about the
upload path, so the same plot works for any link x cloud pair x scheme comparison.

This experiment lives in `experiment/exp1-throughput-comparison/`; a sibling
directory holds each later experiment, so every figure keeps its own data, script
and virtual environment.

## Layout

```text
experiment/
├── exp1-throughput-comparison/   # this experiment
│   ├── plot_throughput.py        # two-panel grouped strip plot: mean bar + jittered dots + whisker
│   ├── data/                     # long-format measurement CSVs
│   │   ├── throughput-10g.csv    # synthetic template (replace with real runs)
│   │   └── throughput-100g.csv
│   ├── output/                   # generated PNG + PDF (committed)
│   └── requirements.txt
└── exp2-.../                     # next experiment, same structure
```

## Visual encoding

The figure has two panels, `(a) ~10 GB transfer` and `(b) ~100 GB transfer`. The
prefix names the amount of data moved in the transfer, not a link bandwidth, and
the tilde marks the order of magnitude. Both panels report throughput in Gbps, so
the two transfer sizes can be compared bar by bar without a mental unit
conversion. Inside one panel each bar answers one cell of `3 links x 4 schemes x
2 object-storage pairs`:
one link is a group of eight bars, and every scheme appears twice — plain fill for
`GCS→GCS`, diagonal hatching for `non-GCS→GCS`. `GCS→GCS` is Google Cloud Storage
to Google Cloud Storage on both ends; `non-GCS→GCS` reads from a non-Google object
store and writes to Google Cloud Storage. GCS is the official abbreviation for the
GCP object store; the other pair is described by what it is not, because the
source side is any S3-compatible store (Vultr Object Storage in the current runs)
and naming one vendor would understate the claim.

| Element | Meaning |
|---|---|
| Bar height | Mean of the runs |
| Black dots | Every individual run, jittered horizontally so they do not overlap |
| Whisker on top | Standard deviation by default; `--err sem` or `--err ci` for the others |
| Plain fill | `GCS→GCS` — Google Cloud Storage to Google Cloud Storage |
| Diagonal hatching | `non-GCS→GCS` — non-Google object store to Google Cloud Storage |
| Bar colour | Scheme: Skyplane / Rclone / GST / SkyFlow |
| Shared legend on the right | Schemes by colour, storage pairs by fill style |
| Bold label under each group | Link, source region -> destination region (`Asia→US West`) |

The two storage pairs of one scheme sit next to each other on purpose: they answer
the same link question, so a wide gap would make them read as unrelated groups.
Bars are kept narrow with a clear gutter for the same reason: eight wide bars
would collapse back into "one mean per column" and the dots would merge into a
blob. Both the link and the storage-pair wording is set by `LINKS`,
`LINK_LABELS`, `SRC_PAIRS`, `SRC_PAIR_LABELS` and `SRC_PAIR_HATCH` at the top of
the script.

## Data format

```csv
link,src_pair,scheme,run,value
asia-us west,GCS→GCS,SkyFlow,1,780.214
asia-us west,GCS→GCS,SkyFlow,2,791.003
```

| Column | Allowed values |
|---|---|
| `link` | Source region -> destination region, e.g. `asia-us west` (must match `LINKS`) |
| `src_pair` | `GCS→GCS`, `non-GCS→GCS` (must match `SRC_PAIRS`) |
| `scheme` | `Skyplane`, `Rclone`, `GST`, `SkyFlow` |
| `run` | 1..N, one row per repetition (N = 5 in the paper) |
| `value` | The rate column: Mbps in the 10 GB sheet, Gbps in the 100 GB sheet |

Panel (a) is scaled by `1e-3` because its sheet stores Mbps while the 100 GB sheet
stores Gbps; that is a unit change only, so both panels print the same quantity.
If a sheet already holds Gbps, edit the factor in `main()` rather than the CSV.

An empty combination is skipped rather than drawn as a zero-height bar, so a
partially filled sheet still produces a truthful figure.

## Setup

```bash
python3 -m venv .venv
.venv/bin/pip install -r requirements.txt
```

## Usage

```bash
# Synthetic data with the same schema as the real harness output.
.venv/bin/python plot_throughput.py --write-demo data/throughput-10g.csv --demo-scale 10g
.venv/bin/python plot_throughput.py --write-demo data/throughput-100g.csv --demo-scale 100g

# Two-panel figure: (a) ~10 GB transfer, (b) ~100 GB transfer, both in Gbps.
# The default --out already names the figure after its content.
.venv/bin/python plot_throughput.py \
  --data-10g data/throughput-10g.csv --data-100g data/throughput-100g.csv

# Single panel, when only one scenario is being shown.
.venv/bin/python plot_throughput.py --data data/throughput-10g.csv \
  --out output/figure-a-10g --ylabel "Throughput (Mbps)" \
  --title "~10 GB transfer: throughput per link and cloud pair"
```

Every run writes `output/<name>.png` at 300 dpi and `output/<name>.pdf` for the
camera-ready submission.

## Options worth knowing

| Flag | Default | Effect |
|---|---|---|
| `--out` | `output/throughput-comparison` | Output path without extension; the default names the file after its content |
| `--data-10g` / `--data-100g` | empty | One CSV per panel; passing both draws the two-panel figure |
| `--data` | empty | Single-panel mode: one CSV, no panel letter |
| `--err` | `sd` | Whisker meaning: `sd`, `sem` (standard error) or `ci` (95% CI) |
| `--note` | `5` | Run count printed as a caption hint; keep it equal to the real N |
| `--seed` | `7` | Jitter seed; fixed so the same CSV always yields the same figure |
| `--ylabel-10g` / `--ylabel-100g` | `Throughput (Gbps)` / `Throughput (Gbps)` | Axis label only |
| `--ylim` / `--ylim-10g` / `--ylim-100g` | auto | Y-axis cap; runs above it are dropped and the script prints how many, so the caption can say so |
| `--ylabel` / `--title` | — | Single-panel mode only |

## Notes

- The synthetic CSVs exist only to lay the figure out before the real measurements
  land. Delete them once real data is in place; the schema stays the same.
- `.venv/` is gitignored; the script, `data/` and the rendered figures in
  `output/` are tracked, so the current figure is visible from the repository.
