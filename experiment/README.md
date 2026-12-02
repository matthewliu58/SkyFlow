# Experiment figures

Paper figures for the SkyFlow evaluation. The scripts are data-driven: measurements
go into a long-format CSV, the script only draws. Nothing here knows about the
upload path, so the same plot works for any link x cloud pair x scheme comparison.

## Layout

```text
experiment-plots/
├── plot_throughput.py      # grouped strip plot: mean bar + jittered dots + whisker
├── data/                   # long-format measurement CSVs
│   ├── throughput-10g.csv  # synthetic template (replace with real runs)
│   └── throughput-100g.csv
├── output/                 # generated PNG + PDF (gitignored)
└── requirements.txt
```

## Visual encoding

Each bar answers one cell of `3 links x 2 object-storage pairs x 4 schemes`. Both
storage pairs read from GCS (Google Cloud Storage) — the official abbreviation for
the GCP object store — and only the destination store changes. Vultr Object
Storage has no standard short form, so the vendor name is kept rather than
borrowing "S3", which is an AWS product name.

| Element | Meaning |
|---|---|
| Bar height | Mean of the runs |
| Short white line inside the bar | Median (a mean alone hides a skewed tail) |
| Black dots | Every individual run, jittered horizontally so they do not overlap |
| Whisker on top | Standard deviation by default; `--err sem` or `--err ci` for the others |
| Plain fill | `GCS→GCS` — Google Cloud Storage to Google Cloud Storage |
| Diagonal hatching | `GCS→Vultr` — Google Cloud Storage to Vultr Object Storage |
| Bar colour | Scheme: Skyplane / Rclone / GST / SkyFlow |
| Bottom row of labels | Link, source region -> destination region (`asia-us west`) |

The two storage pairs of one link are packed together on purpose: they answer the
same link question, so a wide gap would make them read as four unrelated groups.
Bars are kept narrow with a clear gutter for the same reason: four wide bars would
collapse back into "one mean per column" and the dots would merge into a blob.

`LINKS`, `SRC_PAIRS` and `SRC_PAIR_HATCH` at the top of the script decide which
links are drawn and which fill style each pair gets.

## Data format

```csv
link,src_pair,scheme,run,value
asia-us west,GCS→GCS,SkyFlow,1,780.214
asia-us west,GCS→GCS,SkyFlow,2,791.003
```

| Column | Allowed values |
|---|---|
| `link` | Source region -> destination region, e.g. `asia-us west` (must match `LINKS`) |
| `src_pair` | `GCS→GCS`, `GCS→Vultr` (must match `SRC_PAIRS`) |
| `scheme` | `Skyplane`, `Rclone`, `GST`, `SkyFlow` |
| `run` | 1..N, one row per repetition (N = 5 in the paper) |
| `value` | The metric, in the unit named by `--ylabel` |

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

# Figure A: 10G scenario, one-shot transfer throughput.
.venv/bin/python plot_throughput.py --data data/throughput-10g.csv \
  --out output/figure-a-10g --ylabel "Throughput (Mbps)" \
  --title "10G scenario: one-shot transfer throughput per link and cloud pair"

# Figure B: 100G scenario, sustained throughput.
.venv/bin/python plot_throughput.py --data data/throughput-100g.csv \
  --out output/figure-b-100g --ylabel "Sustained throughput (Gbps)" \
  --title "100G scenario: sustained throughput per link and cloud pair"
```

Both commands write `output/<name>.png` at 300 dpi and `output/<name>.pdf` for the
camera-ready submission.

## Options worth knowing

| Flag | Default | Effect |
|---|---|---|
| `--err` | `sd` | Whisker meaning: `sd`, `sem` (standard error) or `ci` (95% CI) |
| `--note` | `5` | Run count quoted in the legend; keep it equal to the real N |
| `--seed` | `7` | Jitter seed; fixed so the same CSV always yields the same figure |
| `--ylabel` | `Throughput (Mbps)` | Axis label only — the script never rescales `value` |
| `--title` | empty | Figure title; leave empty when the caption covers it |

## Notes

- The synthetic CSVs exist only to lay the figure out before the real measurements
  land. Delete them once real data is in place; the schema stays the same.
- For a makespan figure, keep the schema and pass `--ylabel "Makespan (min)"`.
  The bars then read "lower is better", which belongs in the caption.
- `output/` and `.venv/` are gitignored; the script and `data/` are tracked.
