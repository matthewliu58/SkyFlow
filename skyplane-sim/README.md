# skyplane-sim

A Python simulation of **Skyplane's data-transfer core**, used as comparison
baseline #1 for SkyFlow. It reproduces what Skyplane does on the wire --
object chunking, parallel TCP connections, VM overlay relays, destination
reassembly and multipart upload -- while deliberately skipping its planning
side (cost/throughput solver, VM provisioning, bandwidth tiering).

Reference:
- Source: https://github.com/skyplane-project/skyplane (`skyplane/gateway/`)
- Paper: "Skyplane: Optimizing Transfer Cost and Throughput Using Cloud-Aware
  Overlays", NSDI '23 (https://www.usenix.org/conference/nsdi23/presentation/jain)

## What is ported from Skyplane

| skyplane-sim module          | skyplane counterpart                          |
| ---------------------------- | --------------------------------------------- |
| `skyplane_sim/protocol.py`   | gateway wire header (simplified framing)      |
| `skyplane_sim/chunk_store.py`| `skyplane/gateway/chunk_store.py`             |
| `skyplane_sim/operators.py`  | `GatewaySender` (multi-connection parallel TCP)|
| `skyplane_sim/storage.py`    | `skyplane/obj_store/` (S3 / GCS / local)       |
| `skyplane_sim/daemon.py`     | `gateway_daemon.py` + `gateway_daemon_api.py`  |
| `skyplane_sim/cli.py`        | `skyplane cp` client orchestration             |

Simplifications vs. the paper (intentional, this is a transfer-mechanism
baseline, not a reimplementation):
- No solver / planning: the relay topology is **entirely declared in the
  config file** (any number of VMs, >= 1). No VM provisioning either --
  bring your own VMs.
- Single overlay layer: `src_gateway -> relays -> dst_gateway`, one hop.
- No TLS / E2EE / compression. Bandwidth tiering is replaced by one optional
  **aggregate** rate cap (`max_rate_MBps` / `--max-rate-mbps`): a token bucket
  at the src_gateway throttles every connection and every object together, so
  the wire rate is a knob you set instead of something a planner derives.
- Destination buffers all chunks on disk, then uploads parts in parallel
  (S3 multipart / GCS compose) once complete.

## Topology

```
client (CLI, orchestration + metrics)
   | HTTP: list objects / dispatch transfer / poll status
   v
src_gateway VM -- chunks round-robin, N parallel TCP per relay --> relays --forward--> dst_gateway VM
                                                                                        (reassemble + write dest store)
```

Every VM runs the same daemon; roles come from the config:
- `src_gateway` (exactly 1): reads the source store and dispatches chunks
- `dst_gateway` (exactly 1): receives, reassembles, writes the destination
  store; also acts as a relay
- `relay`: pure forwarder
- With a single VM all roles collapse onto it (loopback forwarding).

## Setup

```bash
python3 -m venv .venv && .venv/bin/pip install -r requirements.txt
cp config.example.yaml config.yaml   # fill in your VM hosts/roles
```

Credentials are taken from the default chains on each VM (AWS IAM role /
GCP ADC); nothing secret goes into the config.

On every VM in the config:

```bash
rsync -a skyplane-sim/ vm:/opt/skyplane-sim/
ssh vm 'cd /opt/skyplane-sim && nohup python3 -m skyplane_sim.daemon \
    --config config.yaml --name <this-vm-name> > daemon.log 2>&1 &'
```

## Run a transfer

```bash
.venv/bin/python -m skyplane_sim cp s3://src-bucket/prefix gs://dst-bucket/prefix \
    --config config.yaml --report report.json
```

Flags: `--chunk-size-mb`, `--num-connections`, `--parallel-objects`,
`--max-rate-mbps`, `--timeout`. The report contains total bytes, elapsed time,
throughput (MB/s), the applied `max_rate_MBps` (`null` when unlimited) and
per-relay byte counts.

`--max-rate-mbps N` caps the **aggregate** send rate at N MB/s (10^6 bytes/s);
`0` disables throttling and the config file value applies when the flag is
omitted. Because the bucket lives on the src_gateway and is shared by all
worker threads, `--parallel-objects` and `--num-connections` cannot multiply
the cap. It is the counterpart of rclone `--bwlimit`, which is also aggregate.

## Local demo (no cloud needed)

```bash
mkdir -p demo/src demo/dst && dd if=/dev/urandom of=demo/src/a.bin bs=1m count=50
# use a config with host: 127.0.0.1 and one or more local daemons
.venv/bin/python -m skyplane_sim cp demo/src demo/dst --config config.yaml
```

## Tests

```bash
.venv/bin/pip install -r requirements-dev.txt
.venv/bin/python -m pytest tests/ -v
```

`tests/test_e2e.py` spins up real daemon subprocesses on localhost and
covers both the 1-VM and multi-VM relay topologies with byte-exact checks.

## Comparison protocol (vs SkyFlow / rclone)

Use the same dataset and endpoints for all three tools and compare
`total_bytes / elapsed_s` from each tool's JSON report
(`throughput_MBps`, same field name in the rclone-migration result):

1. skyplane-sim: `--report report.json`
2. rclone: `rclone-migration/result.json`
3. SkyFlow: measured via client-plugin / data-proxy logs.

To compare at a fixed rate instead of at the link ceiling, pass the same cap to
every tool (skyplane-sim `--max-rate-mbps 50`, rclone `BW_LIMIT=50M`) and quote
the `max_rate_MBps` / `bwlimit` field from each report. Without a cap the numbers
are link-limited and rclone's TLS and this tool's plaintext TCP stop being
comparable.
