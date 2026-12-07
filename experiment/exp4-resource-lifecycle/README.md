# exp4 — Scaling mechanism and resource lifecycle

What this experiment answers: **given the bursty demands a node actually sees, how do
we choose the retention parameters so that warm reuse pays for itself?** It is the
follow-up to exp3, which shows *when* SkyFlow scales out; this one shows why the node
keeps a VM after a burst, and how long is worth keeping it.

## The figures

| Script | Output | What it shows |
| --- | --- | --- |
| `spike_interval_definition.py` | `output/fig1a-spike-interval-definition` | 2x2 grid of four burst shapes on independent time axes: several short spikes; one long spike with many triggers; small spikes followed by a large one; and a large spike followed by several small ones. Each gap between adjacent spikes is one `time between consecutive spikes` observation. |
| `retention_decision.py` | `output/fig1-burst-cases` | A histogram of burst gaps from a real trace, shaded by which policy can shield the gap: dark grey = both policies shield it, mid grey = only adaptive shields it, light grey = neither. `fixed 43%` vs `adaptive 70%` is called out — the mid-grey band is the cases a static window cannot shield. |
| `retention_decision.py` | `output/fig2-t0-selection` | The cost of that coverage: sweeping T0 trades react latency P50 against idle cost. The flat region (5–10 min) is where a reasonable T0 is chosen from the observed cases, not a marked optimum. |
| `react_breakdown.py` | `output/fig3-react-breakdown` | The payoff of a warm hit: horizontal stacked bars, cold start vs dormant reuse at P50 and P95, split into request / prepare / route / usable. Dormant reuse skips preparing a fresh VM (no file copy), so its react is a short wake-up. The negative side of the story is in Fig. 2: holding VMs longer to raise the hit rate increases idle cost. |

All four are 6.4 x 4.8 in (1920 x 1440 px at 300 dpi).

The narrative in Sec. 5.2 is three steps:
1. **The cases.** Figure 1a defines what a spike and the gap between consecutive
   spikes are; Figure 1 then shows the gaps a node actually sees and why adaptive
   retention shields more of them than a fixed window.
2. **Choosing the parameter.** Figure 2 shows the latency/cost trade-off and where a
   reasonable T0 sits — from the cases, not a handed-down constant.
3. **What a covered case is worth.** Figure 3 shows that a warm hit deletes the
   prepare phase — the latency gain the policy is buying with its idle cost.

## Layout

```
exp4-resource-lifecycle/
├── demo_data.py            # synthetic CSVs (--write-demo), seed-fixed
├── figure_style.py         # palette + save(); tight=False keeps the page exact
├── spike_interval_definition.py  # Fig. 1a: spike-interval schematic
├── retention_decision.py   # Fig. 1 + Fig. 2
├── react_breakdown.py      # Fig. 3
├── data/                   # CSVs (demo now, real runs later)
└── output/                 # png + pdf, committed on purpose
```

## Data contract

```text
burst-cases.csv       interval_s             many burst intervals from a real trace
warm-hit.csv          interval_s,fixed_rate,adaptive_rate,n_bursts
param-sweep.csv       param,label,value,latency_p50_s,latency_p95_s,cost_usd,
                                             warm_hit_rate,cold_starts
react-runs.csv        strategy,burst_id,request_s,prepare_s,route_s,usable_s
                                             request resources / prepare environment
                                             (copy files) / compute route / usable
```

`burst-cases.csv` feeds Fig. 1. `param-sweep.csv` carries four sweeps, one per core
retention parameter (T0, λ, τ, Tθ); Fig. 2 plots the T0 sweep. Within a sweep only
that parameter moves; the other three stay at baseline. `react-runs.csv` feeds Fig. 3:
the end-to-end latency is *derived* by summing the phase columns, never stored, so bar
lengths and printed numbers cannot disagree. `warm-hit.csv` is kept as raw coverage
data for the text, but is not plotted.

## Usage

```bash
python3 -m venv .venv && .venv/bin/pip install -r requirements.txt

.venv/bin/python retention_decision.py --write-demo  # regenerate all CSVs + Fig. 1 & 2
.venv/bin/python spike_interval_definition.py        # Fig. 1a
.venv/bin/python react_breakdown.py                  # Fig. 3

# same drawing, different page size
.venv/bin/python retention_decision.py --width 7 --height 5
```

`--write-demo` writes all CSVs, so run it once and then redraw each figure on its own.
Every demo number is synthetic; replace the CSVs with real runs before the figures go
into the paper.

## Measurement protocol (for the real runs)

1. **Extract burst cases from a real trace.** Use the CESNET-TimeSeries24 dataset
   (institution-subnet level, 10-minute aggregation, `n_bytes`) and record the gap
   between consecutive scale-out bursts (a burst is a run of consecutive triggers).
   Compress onto the experiment axis by a factor `k` with
   `k <= median_burst_duration / (3 * TickerInterval)` (with a 30 min median burst
   and 30 s tick, `k <= 20`); divide T0 and the decay window by the same `k`. Print
   `k` in the caption.
2. **Same trace, same injection instant** for both strategies, alternated A/B/A/B, at
   least 20 bursts each. Otherwise drift looks like a strategy difference.
3. **Dormant must be warm.** Measure the second and later bursts, with the VM already
   in `DORMANT` and inside its retention window. A burst straight after a scale-out
   measures retention, not wake-up.
4. **The load has to trip the threshold.** Peak offered load must exceed link capacity
   (~1.1x) with a baseline around half of it; a trace that never overloads the link
   proves nothing.
5. **Route and usable are shared.** Once a VM exists, both strategies compute the route
   and forward the first task. Only `request_s` (wake-up vs fresh allocation) and
   `prepare_s` (copy files into a fresh VM vs already warm) differ; `prepare_s` is zero
   for dormant reuse.
6. **Cost is derived, not measured.** Multiply observed VM-hours by the provider's
   published unit price and state the price list in the caption. A cost number without
   a price list is not a result.

## What would falsify the claim

- dormant P50 end-to-end is **not** at least 3x below cold start;
- the dormant row still shows a non-zero prepare phase (the parked VM is not warm);
- adaptive does not win in the middle gap band of the real burst cases;
- the T0 sweep never flattens — if cost keeps buying latency to the largest T0, the
  sweep has not reached the interesting region yet;
- raising Tθ never changes latency — the Permanent threshold is above every r(t) the
  workload ever reaches.

Write these down before looking at the results. If any of them fails, the takeaway has
to change, not the figure.
