# control-plane

SkyFlow's **control plane (the "brain")**: one instance per node (cloud region), responsible for routing, elastic scaling, Envoy gateway management, and cross-node state sync. API listens on **:8081**, embedded etcd on **2379/2380**, and it starts a local Envoy (business port **8090**, admin **9901**).

## How It Works

### 1. Routing (routing/)

- Each VM's data-plane reports telemetry every 10s (bandwidth, load, virtual queue, continent/region); the control plane maintains a global topology graph from it (`update-graph.go`)
- Edge weight = bandwidth price + queue backlog (`PhysicalEdgeWeight`); the price table comes from `bandwidth-price.json` (**loaded relative to the executable's directory**)
- `shortest-algorithm.go` runs Dijkstra to pick the best path; `ComputeAdmissionRate` in `flow-control.go` derives an admission rate (Mbps) based on Lyapunov / Max-Weight ideas
- Hops contract returned to the client: **intermediate hops are always `nodeIP:8090` (the Envoy gateway); the last hop is the destination IP** (`routing.go`)

### 2. Elastic scaling (scaling/)

- `auto-fsm.go`: a state machine driven by virtual-queue backlog and volatility signals, automatically provisioning/tearing down VMs on Vultr/GCP/AWS (`scaling/{vultr,gcp,aws}/`)
- `manual-fsm.go`: operator-triggered, entry point `POST /api/v1/scaling`
- `deploy-proxy.go` scale-out deployment order (cross-module contract):
  1. Push and start data-proxy over SSH (BBR tuning, pgrep verification, 8095 health check)
  2. Rewrite `control_host` in the staged data-plane config → this node's public IP:8081, then deploy data-plane
  3. Call `POST http://127.0.0.1:8081/envoy/cfg/setTargetIps` to register the new VM's `publicIP:8095` into Envoy (`del` on scale-in)

### 3. Envoy gateway management (pkg/envoy-manager/)

- `config-renderer.go` renders a static config to `envoy_config` (default `/root/envoy-mini.yaml`): one listener per enabled port, `prefix "/"` routes everything to `target_cluster` (STATIC + ROUND_ROBIN); backends get `GET /health` checks every 5s and are ejected after 2 consecutive failures
- The Lua rate-limit filter is **commented out** in the template; Envoy currently only does round-robin load balancing — hop-by-hop forwarding is handled by data-proxy
- Backend addresses come from two sources: `proxy.ips` in config at startup (each rendered as `IP:8095`), and dynamic add/del via the `setTargetIps` API at runtime
- On hot-reload failure, GlobalCfg and the on-disk config **roll back together**, staying consistent with the running Envoy; scaling to zero renders an explicitly empty config instead of an invalid empty endpoints list

### 4. State sync (sync/)

Embedded etcd server + client provide decentralized horizontal sync of aggregated VM state across control-plane instances; `storage.CalcClusterWeightedAvg` computes cluster-wide weighted averages every 30s for routing/scaling.

## HTTP API (:8081)

| Method | Path | Caller | Description |
|---|---|---|---|
| GET | `/health` | ops | Health check |
| POST | `/api/v1/routing` | client-plugin | Routing; body is `EndPoints`, returns `{routing:[{hops,rate}]}` |
| POST | `/api/v1/vm/receive` | data-plane | Receives telemetry reports and probe results |
| GET | `/api/v1/probe/tasks` | data-plane | Dispatches TCP probe tasks (targets from `probe-targets.json`) |
| POST | `/api/v1/scaling` | ops | Manual scale-out/in |
| POST | `/envoy/port/create` | ops | Add an Envoy listener port, body `{"port": 8091}` |
| POST | `/envoy/port/disable` | ops | Disable a port |
| POST | `/envoy/cfg/setTargetIps` | scaling flow / ops | Add/del backends; requires `Action: add|del` header |
| GET | `/envoy/cfg/query` | ops | Inspect the current Envoy global config |
| GET | `/config/port_bandwidth` | Envoy Lua | Per-port bandwidth config |

Manual backend registration example:

```bash
curl -X POST http://<control-node>:8081/envoy/cfg/setTargetIps \
  -H 'Action: add' -H 'Content-Type: application/json' \
  -d '[{"ip": "<data-proxy-machine-public-IP>", "port": 8095}]'
```

## Configuration `config.yaml`

```yaml
port: "8081"
envoy_path_base: "/root"              # dir for Envoy logs / rendered artifacts
envoy_path: "/root/envoy"             # Envoy executable
envoy_config: "/root/envoy-mini.yaml" # rendered Envoy config
server_list: ["<node1-IP>", ...]      # all etcd cluster nodes
server_ip: "<this-machine-public-IP>" # this node's IP
data_dir: "/root/etcd"                # etcd data directory

scaling:                              # used by scale-out deployment
  username: "root"
  local_path_proxy: "./install/data-proxy"   # local binary to push
  remote_path_proxy: "/root/data-proxy"
  binary_proxy: "data-proxy"
  local_path_plane: "./install/data-plane"
  remote_path_plane: "/root/data-plane"
  binary_plane: "data-plane"
  config: '{"apiKey":"...","region":"ewr"}'  # cloud provider API credentials
  private_key: "/root/.ssh/id_rsa"

node:
  provider: "vultr"                   # gcp | aws | vultr | ...
  continent: "NorthAmerica"           # the only field used for bandwidth price lookup
  ip: { private: "0.0.0.0", public: "<this-machine-public-IP>" }

proxy:
  ips: ["<data-proxy-IP>", ...]       # initial Envoy backends (each registered as :8095)
```

`server_ip` / `server_list` / `node.ip.public` must stay consistent; `role-control.sh --server-ip` rewrites all three.

## Build & Run

```bash
./run.sh              # build → restart → verify listener (also starts the local Envoy)
./run.sh --stop
```

Whole-machine bootstrap (repo root; installs Envoy with the control plane when missing):

```bash
./role-control.sh --server-ip <this-machine-public-IP>
# optional: --skip-env --skip-tuning --skip-envoy --stop
```

Note: `bandwidth-price.json` and `probe-targets.json` are loaded from the executable's directory; if price lookups return zero in local tests, make sure the JSON sits next to the binary.

## Testing

```bash
gofmt -l . && go vet ./... && go test -race ./...
```

Coverage: graph updates / congestion-shifts-path regression, admission rate, scaling state machines, setTargetIps response-code validation, Envoy rendering (zero/multiple backends), hot-reload failure rollback, and more.

## Known Coupling

Port 8081, the data-proxy binary name, and health-check port 8095 are currently hardcoded in the deploy/registration flow; they should be read from config to decouple.