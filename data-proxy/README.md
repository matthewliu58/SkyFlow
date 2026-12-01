# data-proxy

SkyFlow's **data forwarding proxy**: runs on every data VM and is the hop that actually moves bytes along the overlay path. It forwards requests hop-by-hop according to the hops chain in request headers, with the last hop writing directly to the destination cloud storage; it also converts TCP write-stall time into a "virtual queue" backpressure signal for scaling decisions. Listens on **:8095** (`port` in config.yaml, default 8095).

## How It Works

### 1. Hop-by-hop forwarding (main.go `handler`)

`router.NoRoute` catch-all: **any path** (e.g. `/bucket/object`) enters the forwarding handler; no route pre-registration needed.

Forwarding protocol (request headers):

| Header | Meaning |
|---|---|
| `x-hops` | Comma-separated `ip:port` chain (written by the client or the control-plane routing result) |
| `x-index` | Current hop index, defaults to 1 |
| `X-Dest-Type` | Destination type; when `remote-disk`, the last hop does not rewrite the method |
| `X-Pre` | Log tracing ID |

Logic:

```
request arrives → newIndex = x-index + 1 → target = hops[newIndex-1]
  not the last hop: forward over http with the original method, stream the body through, set x-index to newIndex
  last hop (newIndex == len(hops)):
    destination is not remote-disk → rewrite to https PUT writing directly to cloud storage (Bearer etc. passed through)
    destination is remote-disk     → keep the original method, forward to the receiver
```

- The request body `r.Body` is used directly as the forwarding body — **the file is never buffered**; the response body is streamed back via `io.Copy`
- Connection pool reused per target (`MaxIdleConnsPerHost=50`, certificate verification skipped for https)
- Missing `x-hops` returns 400; index out of range / forwarding failure returns 503

So **data-proxy is a complete forwarding hop on its own and does not depend on Envoy**; Envoy is merely the node-level round-robin gateway in front of it (8090 → 8095). For testing, the client can use `?hops=<ip>:8095` to bypass Envoy entirely.

### 2. Virtual-queue backpressure (queue/)

The real congestion signal is not process memory but **TCP write-stall time** (Write blocks when the downstream peer is not draining):

- `timingConn`: wraps every outbound connection (including the layer under TLS), timing each Write and counting bytes
- `stallWriter`: measures write stalls on the response path back to the previous hop / client
- `queue.RecordWrite` accumulates stall time into virtual-queue backlog; `TransferStart/End` counts the whole forwarding lifetime (including the upload body stream)
- `GET /queueInfo` exposes the backlog metric → collected by the co-located data-plane every 10s → consumed by the control-plane scaling state machine

### 3. Health checks (health/)

- `GET /health`: 200 when on / 500 when off (Envoy probes this every 5s and ejects a backend after 2 consecutive failures)
- `GET /healthStateChange?set=off|on`: manual ejection/recovery

## HTTP API (:8095)

| Method | Path | Description |
|---|---|---|
| GET | `/health` | Health check (Envoy's health-probe target) |
| GET | `/healthStateChange?set=on|off` | Toggle health status |
| GET | `/queueInfo` | Virtual-queue backlog metric (collected by data-plane) |
| any | everything else | Forwarded according to `x-hops`/`x-index` |

## Configuration `config.yaml`

```yaml
port: "8095"    # listener port (contract with Envoy backend registration and health checks; do not change casually)
```

## Build & Run

```bash
./run.sh              # build → restart → verify listener
./run.sh --stop
```

Whole-machine bootstrap (repo root; a data node = data-proxy + data-plane):

```bash
./role-data.sh --control-host http://<control-node-IP>:8081
# optional: --skip-env --skip-envoy --skip-tuning --stop
# Envoy is installed but NOT started here; the gateway is started by control-plane or manually when needed
```

Logs: `log/app.log`.

## Testing

```bash
gofmt -l . && go vet ./... && go test -race ./...
```

Coverage: forwarding handler (httptest multi-hop chains, last-hop https rewrite, error codes), virtual-queue accounting, health switch.

## Known Limitations

- The forwarding target URL concatenates only the hop's **IP + original path, without the port** (`scheme://targetIP + RequestURI`); the port is used solely as the connection-pool key. Intermediate hops therefore connect on the scheme's default port (80/443). Single-hop bypass (client connects to `ip:8095` directly, last hop writes to cloud storage on 443) is unaffected; multi-hop across nodes relying on non-default ports needs care
- https forwarding skips certificate verification (`InsecureSkipVerify`) — a convenience trade-off for cloud storage APIs