# SkyFlow

A cross-cloud bulk data transfer platform: builds an overlay network across public clouds with **dynamic routing + backpressure-aware elastic scaling** to move data at low cost and high throughput.

![Service Architecture](service-architecture.png)

## Architecture at a Glance

Two-level resource abstraction: **VMs** (execution units) → **nodes** (cloud regions, scheduling units). Control and data planes are decoupled; control-plane instances sync horizontally via embedded etcd — no central bottleneck.

```
client-plugin ──routing──> control-plane (one per node, embedded etcd + Envoy gateway)
      │                          ↑ telemetry/probe reports      │ scaling / backend registration
      └──data flow──> Envoy:8090 ──round robin──> data-proxy:8095 ──hop by hop──> destination cloud storage
                                              (co-located data-plane:8082 collects backpressure)
```

Core innovations: Lyapunov / Max-Weight routing (edge weight = bandwidth price + queue backlog), and cross-cloud elastic scaling driven by a virtual queue derived from TCP write-stall time.

![Implementation](implementation.png)

## Modules

| Module | Ports | Responsibility | Docs |
|---|---|---|---|
| [client-plugin](client-plugin/) | 8080 | Edge client: chunked streaming transfer, multi-client orchestration, token-bucket rate limiting | [README](client-plugin/README.md) |
| [control-plane](control-plane/) | 8081 (+etcd 2379/2380, Envoy 8090/9901) | Routing, elastic scaling, Envoy management, state sync | [README](control-plane/README.md) |
| [data-plane](data-plane/) | 8082 | Per-VM telemetry + TCP probing, periodic reports to the control plane | [README](data-plane/README.md) |
| [data-proxy](data-proxy/) | 8095 | Hop-by-hop streaming forwarding, last hop writes to cloud storage; backpressure signal source | [README](data-proxy/README.md) |
| [envoy-lua](envoy-lua/) | — | Envoy install / Lua rate-limit scripts (gateway currently round-robin only; Lua not enabled) | inline script comments |
| [skyplane-sim](skyplane-sim/) | — | Baseline #1: Python simulator of the Skyplane transfer kernel | [README](skyplane-sim/README.md) |
| [rclone-migration](rclone-migration/) | — | Baseline #2: direct rclone migration (performance lower bound) | [README](rclone-migration/README.md) |

## Quick Start

Three node roles, one command each. Every role script first prepares the shared per-machine base (Go/tools via `basic-env.sh`, kernel/network tuning via `trans-optimization.sh`), then starts only its own services:

- **control node**: `control-plane` + Envoy gateway (Envoy is installed together with it by default)
- **data node**: `data-proxy` + `data-plane`, deployed as a pair on every forwarding VM
- **client node**: `client-plugin`

```bash
# control node
./role-control.sh --server-ip <this-machine-public-IP>

# data node (data-proxy + data-plane)
./role-data.sh --control-host http://<control-node-IP>:8081

# client node
./role-client.sh --control-host http://<control-node-IP>:8081
```

Common flags: `--skip-env` (Go already installed), `--skip-tuning` (skip BBR/TCP tuning), `--stop`. `role-control.sh` also accepts `--skip-envoy` when Envoy is already installed separately via `install-envoy.sh`. Restart a single module via its own `run.sh`. Kernel/network tuning runs as part of each role script; run `sudo ./trans-optimization.sh` standalone if you want to reapply it alone.

Bootstrap scripts share one common library: `basic-env.sh` is both a sourceable function library (console helpers, `ensure_go`, `ensure_envoy`, `apply_tuning`, `set_control_host`, Vultr UFW disable, Go/apt-tool installers) and a standalone machine installer (`bash basic-env.sh`). The `role-*.sh` scripts source it instead of keeping private copies.

### One-command cluster bootstrap

Copy `machines.conf.example` to `machines.conf` (gitignored, so real hosts and SSH passwords stay local) and list each machine's host, SSH user, password (`-` for SSH key auth), comma-separated roles, and optional extra flags:

```text
# host          user   password|-  roles          [extra flags]
203.0.113.10    root   -           control
203.0.113.11    root   mypass      data
203.0.113.12    root   mypass      data,client
```

Then run from the repo root:

```bash
./deploy-network.sh                  # sync repo + run role scripts in order
./deploy-network.sh --dry-run        # print planned actions, no connections
./deploy-network.sh --only 203.0.113.11 --no-sync   # re-run one host only
```

`deploy-network.sh` syncs the repository to `$HOME/SkyFlow` on each machine and runs the role scripts in dependency order (control → envoy → data → client). A `control` machine already installs Envoy and control-plane starts it; the `envoy` role (via `role-envoy.sh`) is only for a standalone Envoy host. Password auth requires `sshpass` on the machine running `deploy-network.sh`; key auth has no extra dependency.

Start a transfer (details in the [client-plugin README](client-plugin/README.md)):

```bash
# direct: the client moves source cloud → destination cloud itself
curl -X POST http://<client>:8080/api/v1/client/upload -d '{ ...UploadStruct... }'

# proxy: routed by the control plane through the overlay
curl -X POST http://<client>:8080/api/v1/proxy/upload -d '{ ... }'

# testing bypass: skip the control plane, pin the forwarding path (optional &rate= in Mbps)
curl -X POST 'http://<client>:8080/api/v1/proxy/upload?hops=<ip>:8095&rate=100' -d '{ ... }'

# multi-client: split by weight and transfer in parallel
curl -X POST http://<coordinator>:8080/api/v1/client/largefile/upload \
  -d '{ "vms": [{"ip":"<client1>","weight":3},{"ip":"<client2>","weight":1}], "upload": { ... } }'
```

## Current Status

- Rate-limit master switch `RateLimitEnabled = false` in `client-plugin/upload/upload.go` (pipeline-validation phase); every backend is wired to a token bucket — flip to `true` for global throttling
- The Envoy gateway only does round-robin load balancing + health ejection; Lua rate limiting is not enabled
- Known limitations are listed at the end of each module README (multi-hop port concatenation, fallback-only client-side S3 compose, etc.)

## Development Conventions

- All code comments and documentation in English; every client-plugin change must ship with unit/integration tests
- Per-module verification: `gofmt -l . && go vet ./... && go test -race ./...`
- Config yaml tags must match config.yaml keys verbatim (a mismatch once caused a silent empty-value bug)