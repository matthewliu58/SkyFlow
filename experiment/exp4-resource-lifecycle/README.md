# exp4 — Scaling mechanism and resource lifecycle

What this experiment answers: **is waking a parked VM actually faster than starting a
new one, and what does that speed cost?** It is the follow-up to exp3, which shows
*when* SkyFlow scales out; this one is about how the node is brought back out of
`DORMANT`, and how long it is worth holding onto.

The claim under test is narrow on purpose. A react has four phases: request resources,
prepare the environment (copy files), compute the route, usable (first task forwarded).
A started VM can serve immediately, so there is no separate "start" phase. Dormant reuse
is expected to win because it skips preparing a fresh environment (the parked VM is
already warm) and needs only a short wake-up instead of a fresh allocation. Computing
the route and forwarding the first task are the same in both strategies and must be
drawn as the same number.

## The four figures

Figure order (the `figN-` prefix is the order they appear in Sec. 5.2: mechanism →
attribution → hit rate → cost):

| Script | Output | What it shows |
| --- | --- | --- |
| `lifecycle_timeline.py` | `output/fig1-lifecycle-timeline` | Two panels: r(t)=T0+λ·ξ(t) rising in a burst cluster and decaying in the idle gap, with each burst tagged warm hit / cold start; below it a three-colour node-state strip using the paper's terms ACTIVE / DORMANT / INACTIVE. It reads as the node's lifecycle: scale out to serve, sleep with a VM kept while r is high, release once r decays. The internal signals (ξ, Tθ, PERMANENT) are left to the text. |
| `react_breakdown.py` | `output/fig2-react-breakdown` | Horizontal stacked bars, cold start vs dormant reuse at P50 and P95, split into request / prepare / route / usable (request resources / prepare environment / compute route / first task usable). The dormant row has no prepare phase. |
| `react_scatter.py` | `output/fig3-react-distribution` | Warm-hit rate vs burst interval: fixed T0 vs adaptive r(t). Both saturate at short intervals and collapse at long ones; adaptive wins in the mid band where recent activity keeps the window open (the shaded region). This is the KPI of Sec. 5.2.2 the latency figures cannot show: how many scale-outs retention turns into cheap warm reuses. |
| `tradeoff.py` | `output/fig4-latency-cost-tradeoff` | The T0 sweep as a latency/cost trajectory, plus a static over-provision reference point. No optimum is marked: the shape is the result. |

All four are 6.4 in wide at 300 dpi (1920 px); height is 4.8 in (1440 px) except
`fig1-lifecycle-timeline`, which is 4.2 in (1260 px) so its two stacked panels read
well on one page, matching exp1-exp3.

## Layout

```
exp4-resource-lifecycle/
├── demo_data.py            # synthetic CSVs (--write-demo), seed-fixed
├── figure_style.py         # palette + save(); tight=False keeps the page exact
├── lifecycle_timeline.py   # Fig. 1
├── react_breakdown.py      # Fig. 2
├── react_scatter.py        # Fig. 3
├── tradeoff.py             # Fig. 4
├── data/                   # CSVs (demo now, real runs later)
└── output/                 # png + pdf, committed on purpose
```

## Data contract

```text
burst-trace.csv      time_s,offered_load        normalised demand, 1.0 = link capacity
lifecycle-events.csv time_s,state,vms           one row per FSM segment (legacy fixed-window view)
retention-dynamic.csv time_s,offered_load,xi,r_s,t0_s,t_theta_s,permanent,vms,state
                                                 per-sample adaptive retention trajectory for Fig. 1
react-runs.csv       strategy,burst_id,request_s,prepare_s,route_s,usable_s
                                                 request resources / prepare environment
                                                 (copy files) / compute route / usable
warm-hit.csv         interval_s,fixed_rate,adaptive_rate,n_bursts
retention-sweep.csv  strategy,t0_min,latency_p50_s,latency_p95_s,cost_usd,cold_starts
```

`react-runs.csv` is the important one: the end-to-end latency is *derived* by summing
the five phase columns, never stored, so the bar length in Fig. 2 and the dot in Fig. 3
can never disagree with the numbers printed inside the bars.

`retention-sweep.csv` carries one row per T0 and one row for the static
over-provision reference (empty `t0_min`). Only T0 moves between rows: decay and the
permanent threshold stay fixed, otherwise the trajectory folds back on itself and the
curve stops being readable as "one knob, from slow-and-cheap to fast-and-expensive".

## Usage

```bash
python3 -m venv .venv && .venv/bin/pip install -r requirements.txt

.venv/bin/python lifecycle_timeline.py --write-demo   # regenerate demo CSVs + Fig. 1
.venv/bin/python react_breakdown.py                   # Fig. 2
.venv/bin/python react_scatter.py                     # Fig. 3
.venv/bin/python tradeoff.py                          # Fig. 4

# same drawing, different page size
.venv/bin/python react_breakdown.py --width 8 --height 6
```

`--write-demo` writes all four CSVs, so run it once and then redraw any figure on its
own. Every demo number is synthetic; replace the CSVs with real runs before the figures
go into the paper.

## Measurement protocol (for the real runs)

1. **Same trace, same injection instant** for both strategies, alternated A/B/A/B, at
   least 20 bursts each. Otherwise drift in the cloud account looks like a strategy
   difference.
2. **Dormant must be warm.** Measure the second and later bursts, with the VM already
   in `DORMANT` and still inside its retention window. Measuring straight after a
   scale-out measures retention, not wake-up.
3. **The load has to trip the threshold.** Peak offered load must exceed link capacity
   (~1.1x) and the baseline sit around half of it; a trace that never overloads the
   link never triggers a scale-out and the run proves nothing.
4. **Route and usable are shared.** Once a VM exists, both strategies must compute the
   route and forward the first task. Only `request_s` (wake-up vs fresh allocation) and
   `prepare_s` (copy files into a fresh VM vs already warm) differ; `prepare_s` is zero
   for dormant reuse.
5. **Cost is derived, not measured.** Multiply the observed VM-hours by the provider's
   published unit price and state the price list in the caption. A cost number without
   a price list is not a result.

The trace itself comes from the CESNET-TimeSeries24 dataset (institution-subnet level,
10-minute aggregation, `n_bytes`), compressed onto the experiment time axis by a factor
`k` chosen so that a burst still spans many control-loop ticks:

```text
k <= median_burst_duration(trace) / (3 * TickerInterval)
```

With a 30 min median burst and `TickerInterval = 30 s`, `k <= 20`. `T0` and the decay
window are divided by the same `k`. The compression factor must be printed in the
caption, otherwise the latency numbers are not interpretable.

## What would falsify the claim

- dormant P50 end-to-end is **not** at least 3x below cold start;
- the dormant row still shows a non-zero bootstrap phase (means the services were not
  actually still running);
- the trajectory never flattens - if cost keeps buying latency all the way to T0 = 40
  min, then the sweep simply has not reached the interesting region yet;
- the static point is not the fastest point on the page, which would mean the "static
  over-provision" reference under-provisioned.

Write these down before looking at the results. If any of them fails, the takeaway has
to change, not the figure.
