# client-plugin

SkyFlow's **edge client**: runs on the machine that initiates a transfer, chunking data from the source storage and moving it to the destination storage in parallel (optionally across multiple client VMs). Listens on **:8080** (hardcoded in main.go).

## How It Works

### Data flow (fully streaming by default, no disk staging)

```
source storage ──ranged download (HTTP body stream)──> io.ReadCloser ──used directly as upload body──> destination storage ──compose──> final object
```

- `inMemory := true` in `upload/upload.go`: each chunk's download stream is piped straight into the upload stream; the client never buffers the whole file
- S3 source: `GetObject` with `Range: bytes=start-end`, returns the `resp.Body` stream
- GCS source: `NewRangeReader` streaming reader
- After all parts are transferred, `ComposeFile` merges them into the final object at the destination and cleans up the parts (GCS uses server-side tree compose, ≤32 parts per level; S3 uses server-side `UploadPartCopy` by default and keeps the legacy client-side merge as a fallback — see [S3 compose strategy](#s3-compose-strategy))

### Core components

| Path | Responsibility |
|---|---|
| `api/upload-handler.go` | Single-file direct/proxy handlers; proxy mode asks the control plane for a route, with URL bypass support |
| `api/large-file.go` | Multi-client orchestration: split byte ranges by weight → fan out to VMs → coordinator performs the final compose |
| `api/chunk-server.go` | Receives chunk upload/merge requests for remote-disk destinations |
| `upload/upload.go` | `RunChunkedUpload` chunk scheduling + `NewWorkerPool` (MaxConcurrency=10 workers, shared token bucket per path); master switch `RateLimitEnabled` |
| `upload/client.go` / `upload/proxy.go` | Direct / proxy worker implementations; chunk state accessed atomically via `SafeMap.Update` |
| `upload/base/base.go` | `InitInterface` assembles read side (GetFileSize/DownloadFile) + write side (UploadFile/ComposeFile) based on source/dest types |
| `upload/{gcs,s3,local,remote}/` | Proxy-mode backends (forwarded through data-proxy) |
| `upload/{gcs-client,s3-client,remote-client}/` | Direct-mode backends (client talks to cloud storage APIs directly) |
| `upload/split/split.go` | Part naming: `finalName.part.%05d` |
| `ratelimit/ratelimit.go` | `RateLimitedReader` token-bucket throttling wrapper |
| `util/util.go` | `GetGCPShortToken`: service account JSON → short-lived OAuth token |

### Two transfer modes

- **Direct** (`/api/v1/client/...`): the client reads/writes both storage ends itself; neither the control plane nor data-proxy is involved
- **Proxy** (`/api/v1/proxy/...`): first `POST {control_host}/api/v1/routing` to obtain `RoutingInfo{routing:[{hops,rate}]}`; data is forwarded hop-by-hop along the data-proxy chain given by hops, and the last hop writes to cloud storage; `rate` (Mbps) feeds the token bucket

### Rate limiting

Master switch: `var RateLimitEnabled = false` in `upload/upload.go` (**currently OFF
default** while the pipeline is being validated). Flip it to `true` and rebuild to
enable throttling.

- The token bucket is built inside `NewWorkerPool` from the per-path `rate` (Mbps)
in `RoutingInfo`; `Rate <= 0` stays unthrottled.
- Workers assigned to the same path share **one** bucket, so a path is capped at
`rate` in total, not `MaxConcurrency × rate`.
- Limiting exists only on the **proxy** path. The direct branch has no per-path
`rate` at all (`workerNum <= 0`) and always runs with a nil limiter, so
`/api/v1/client/...` is never throttled.

#### Verifying that throttling actually works

Prerequisite: `RateLimitEnabled = true` **and a rebuilt binary**. With the switch
off, `?rate=` is silently inert — nothing in the log will change.

1. Pick a file and a rate that finish well inside `UploadTimeout` (30 min), with a
burst much smaller than the file. Burst is one second of budget and starts out
full:

   | File | `rate` (Mbps) | Burst | Expected wall clock |
   |---|---|---|---|
   | 128 MiB | 50 | 6.25 MB | ≈20 s |
   | 128 MiB | 100 | 12.5 MB | ≈10 s |
   | 256 MiB | 50 | 6.25 MB | ≈41 s |

   Two traps: 1 GiB at `rate=10` needs ≈860 s, comfortably inside the 30 min
   `UploadTimeout`, while `rate=4` (≈34 min) dies on it — leave headroom; and
   `rate=1000` yields a 125 MB burst, so a 64 MiB file is never throttled at all.

2. Run the same payload twice, changing **only** `rate` (path and destination must
be identical):

   ```bash
   # control: unthrottled
   time curl -sS -X POST \
     'http://127.0.0.1:8080/api/v1/proxy/upload?hops=<HOP0>:8095,<DEST>:443&rate=0' \
     -H 'Content-Type: application/json' --data-binary @payload-proxy.json

   # experiment: 50 Mbps
   time curl -sS -X POST \
     'http://127.0.0.1:8080/api/v1/proxy/upload?hops=<HOP0>:8095,<DEST>:443&rate=50' \
     -H 'Content-Type: application/json' --data-binary @payload-proxy.json
   ```

3. Read the evidence out of `log/app.log`:

   ```text
   rate limiter created for path   pathIndex=0 rateMbps=50 bytesPerSec=6553600 burstBytes=6553600
   Worker for redirect init        worker=0 throttled=true rateMbps=50 burstBytes=6553600
   rate limiter applied to reader  throttled=true objectName=...
   UploadFile success, _Time       elapsed=20.6s bytes=67108864 chunkMbps=26.1
   Function finished               elapsed=20.9s bytes=134217728 avgMbps=51.4
   ```

   | What you see | Conclusion |
   |---|---|
   | `avgMbps ≈ rate` (±15%) | Throttling is active |
   | `avgMbps ≈ rate × MaxConcurrency` | Shared bucket regressed to per-worker buckets |
   | `chunkMbps ≈ rate / N` but overall `avgMbps ≈ rate` | Normal: N workers share one bucket |
   | no `rate limiter created` and `throttled=false` | Switch is off, or the binary was not rebuilt |
   | `no routing path: direct mode, rate limiting not applicable` | Direct path — throttling does not exist there |

4. Cross-check against wall clock and the NIC. `sar -n DEV 2 30` on the client
should plateau at `rate/8` MB/s once the first second of burst is spent, and
three rates must land in an inverse ratio (25/50/100 → 4:2:1 ≈ 41/20/10 s). That
inverse ratio is the decisive proof: nothing but `rate` changed, so nothing but
the limiter set the pace.

Note: `avgMbps` spans split + transfer + compose. With `s3_compose_mode: multipart`
compose is nearly free; in `client` mode a large merge inflates the duration and
`chunkMbps` becomes the honest number. Full case with failure modes:
[TESTING.md](TESTING.md) Case 5.

## HTTP API

| Method | Path | Description |
|---|---|---|
| POST | `/api/v1/client/upload` | Single-file direct transfer |
| POST | `/api/v1/proxy/upload` | Single-file proxy transfer; supports `?hops=&rate=` bypass |
| POST | `/api/v1/client/largefile/upload` | Multi-client direct orchestration |
| POST | `/api/v1/proxy/largefile/upload` | Multi-client proxy orchestration |
| POST | `/api/v1/chunk/upload` | Receive a chunk (remote-disk destination) |
| POST | `/api/v1/chunk/merge` | Merge chunks (remote-disk destination) |

### Request body `UploadStruct`

```json
{
  "user":   { "username": "matthew", "priority": 1 },
  "file":   { "file_name": "source-object", "new_file_name": "dest-object",
              "file_start": 0, "file_length": 0 },
  "proxy":  { "local_dir": "" },
  "source": { "type": "s3-cloud",  "interface": { } },
  "dest":   { "type": "gcs-cloud", "interface": { } },
  "end_points": {
    "source": { "ip": "source-node-IP", "provider": "vultr", "region": "ewr1", "id": "" },
    "dest":   { "ip": "dest-node-IP", "provider": "gcp",  "region": "us-central1", "id": "" }
  }
}
```

- `file_length = 0` means "from `file_start` to end of file"; an out-of-range `file_start` returns 400
- `end_points` is only used for routing in proxy mode; optional for direct mode
- Optional header `X-File-Size` provides the file size directly, skipping the GetFileSize probe

### `interface` credentials (by type)

**`s3-cloud`** (AWS / Vultr and other S3-compatible stores):

```json
{ "bucketName": "my-bucket", "region": "ewr1",
  "accessKey": "AK", "secretKey": "SK",
  "endpoint": "https://ewr1.vultrobjects.com", "usePathStyle": true }
```

Leave `endpoint` empty and `usePathStyle=false` for official AWS; S3-compatible stores require `usePathStyle=true`.

**`gcs-cloud`**:

```json
{ "bucket_name": "my-bucket", "token": "optional short-lived OAuth token" }
```

Two credential paths: proxy mode prefers the request-body `token` (passed through as a Bearer header); otherwise the service account JSON pointed to by `gcp_service_account` in `config.yaml` is exchanged for a short-lived token. **Direct mode only accepts the service account file**, not the request-body token.

**`local-disk`** (source only): `interface` may be `{}`; files live under `proxy.local_dir` (backfilled from `local_base_dir` in config when omitted).

**`remote-disk`**:
- As source (SSH read): `{ "ssh_user": "root", "ssh_host": "1.2.3.4", "ssh_port": "22", "ssh_password": "***", "ssh_remote_dir": "/data/" }`
- As destination (chunk receiver): `{ "upload": "http://<receiver>:8080/api/v1/chunk/upload", "merge": "http://<receiver>:8080/api/v1/chunk/merge" }`

### Routing bypass (for testing, skips the control plane)

Adding query params to `/api/v1/proxy/upload` skips the control-plane call entirely:

```bash
# Pin a specific data-proxy (Envoy does not even need to be running)
curl -X POST 'http://<client>:8080/api/v1/proxy/upload?hops=<ip>:8095' \
  -H 'Content-Type: application/json' -d '{ ...UploadStruct... }'

# Via the Envoy gateway + multiple hops + explicit rate (Mbps)
curl -X POST 'http://<client>:8080/api/v1/proxy/upload?hops=<ip>:8090,<ip2>:8095&rate=100' ...
```

- `hops`: comma-separated `ip:port` chain; the last hop is the destination (cloud storage host or remote-disk receiver)
- `rate`: optional; omitted/0 = unthrottled; invalid values return 400; still gated by the `RateLimitEnabled` master switch
- The bypass builds the **same** `RoutingInfo` as a control-plane reply, so downstream rate limiting is identical

### Multi-client orchestration (largefile)

```bash
curl -X POST http://<coordinator-client>:8080/api/v1/client/largefile/upload \
  -H 'Content-Type: application/json' -d '{
  "vms": [ {"ip": "<client1>", "weight": 3}, {"ip": "<client2>", "weight": 1} ],
  "upload": { ...same UploadStruct as single-file... }
}'
```

The coordinator splits `[file_start, file_start+file_length)` into contiguous byte ranges by weight, names each segment `finalName.part.N`, POSTs them concurrently to each VM's `:8080` single-file endpoint, and performs the final compose once all segments complete. Overall timeout is 30 minutes (`LargeFileUploadTimeout`); on timeout all in-flight fan-out requests are cancelled. Negative weights and out-of-range `file_start` return 400.

## Configuration `config.yaml`

```yaml
port: "8080"                                  # informational; the listener is hardcoded to 8080
control_host: "http://<control-node-IP>:8081" # routing in proxy mode (not needed with bypass)
local_base_dir: "/root/storage/"              # default dir for local-disk sources
gcp_service_account: "/root/gcp-service-account.json"  # path to the GCS service account JSON
s3_compose_mode: "auto"                       # S3 merge strategy: multipart | client | auto
```

Note: config is loaded from the **executable's directory**; the binary and config.yaml must sit together (run.sh guarantees this). `local_base_dir` is created at startup (including missing parents); if it is empty or cannot be created, the process logs `local_base_dir not usable` and exits immediately instead of failing mid-transfer.

### S3 compose strategy

`dest.type: "s3-cloud"` selects one of two mergers (`s3_compose_mode`; an empty value means `auto`):

| Value | Behaviour | Object ceiling |
|---|---|---|
| `multipart` | `CreateMultipartUpload` → `UploadPartCopy` × N → `CompleteMultipartUpload`. The storage copies each part internally, so no chunk data passes through the client and no local temp file is written. | 5 TiB (10000 parts × 5 GiB) |
| `client` | Legacy: download every part, append it to a local temp file, re-upload with a single `PutObject`. | 5 GiB (`PutObject` limit) |
| `auto` (default) | Try `multipart` first; on failure fall back to `client` only when the merged object is ≤5 GiB. Anything larger fails with an explicit error instead of downloading tens of GB that the storage would reject anyway. | depends on the path taken |

`UploadPartCopy` is not implemented by every S3-compatible backend. In `multipart` mode an unsupported backend fails loudly; in `auto` mode the switch is logged at `WARN` (`multipart compose failed, falling back to client-side merge`) together with the original error, so that line tells you which path actually ran.

Two cases never use multipart: a transfer that fits in a single chunk (≤64 MiB) keeps the plain `CopyObject` rename, and any `dest.type` other than `s3-cloud` (GCS, remote-disk) is untouched. Switching back is configuration-only — set `client` and restart; no code path of `compose-multipart.go` is executed.

## Build & Run

```bash
./run.sh              # build → kill old instance → start in background → verify listener
./run.sh --no-build   # skip the build, restart the existing binary
./run.sh --stop       # stop only
```

Whole-machine bootstrap (repo root):

```bash
./role-client.sh --control-host http://<control-node-IP>:8081
# optional: --skip-env (Go already installed), --skip-tuning, --stop
```

Logs: `log/app.log` (application), `nohup.out` (background process stdout).

## Example: Vultr → GCS direct transfer

```bash
curl -X POST http://<client>:8080/api/v1/client/upload \
  -H 'Content-Type: application/json' -d '{
  "user": { "username": "matthew", "priority": 1 },
  "file": { "file_name": "big.zip", "new_file_name": "big.zip", "file_start": 0, "file_length": 0 },
  "source": { "type": "s3-cloud", "interface": {
      "bucketName": "src-bucket", "region": "ewr1",
      "accessKey": "VULTR_AK", "secretKey": "VULTR_SK",
      "endpoint": "https://ewr1.vultrobjects.com", "usePathStyle": true } },
  "dest": { "type": "gcs-cloud", "interface": { "bucket_name": "dst-bucket" } }
}'
```

Prerequisite: the GCS service account JSON is present on the client machine and `gcp_service_account` points to it.

## Testing

```bash
gofmt -l . && go vet ./... && go test -race ./...
```

All 15 packages covered: unit tests (splitting/rate limiting/config parsing), regression tests (bypass params, largefile range splitting/timeout/backfill), end-to-end tests (`upload/e2e_test.go`, local source + httptest receiver with byte-level verification), and GCS emulator integration tests.

Manual acceptance cases against live storage (payloads, expected responses, failure modes, `sha256sum` round-trip verification) live in [TESTING.md](TESTING.md).

## Known Limitations

- S3 destination compose defaults to server-side `UploadPartCopy` (5 TiB ceiling). A backend that does not implement it falls back to the legacy client-side merge, which still doubles traffic and caps the object at 5 GiB — see [S3 compose strategy](#s3-compose-strategy)
- When some VMs fail during multi-client orchestration, already-uploaded segments are not cleaned up automatically
- The rate-limit master switch is off by default; flip `RateLimitEnabled = true` once the pipeline is validated
- Data-path HTTP clients carry no `http.Client.Timeout`, because that field bounds the whole request *including the body*: a healthy 512 MiB chunk needs ≈43 s at 100 Mbps and ≈4 s at 1 Gbps, so any "reasonable-looking" total timeout aborts a transfer that is working fine. Liveness comes from `util.NewStreamingHTTPClient` instead: a per-socket stall budget (`util.StreamStallTimeout`, 60 s) re-armed before every read and write, so a peer that stops moving data fails fast while a slow-but-alive transfer keeps running. Dial (15 s), TLS (10 s) and the response-header wait still apply, and the body is bounded by the caller's context (`UploadTimeout`). Metadata calls that only fetch a small JSON keep a total timeout — `s3/get-size.go` (HeadObject, 30 s) and `api/upload-handler.go` (routing request, 10 s)
- Server-side long-running calls get their budget from the response-header wait, not from a client timeout, because the server only answers once the work is done: `util.NewLongRunningHTTPClient` backs `s3/compose-multipart.go` (`multipartRequestTimeout`, 10 min, for `UploadPartCopy` of a 512 MiB chunk) and `remote/compose.go` (`util.MergeTimeout`, 30 s, for the chunk merge)
- The final merge runs on its own context (`util.NewMergeContext`, `util.MergeTimeout` 30 s) rather than on the upload context: `UploadTimeout` is spent on transferring chunks, so a merge that starts with seconds to spare would otherwise fail after all the bandwidth was already paid for. A merge is a short server-side operation, so it gets seconds instead of the upload's minutes
- A chunk owned by a worker is never resubmitted, however long it takes: `ChunkState.InFlight` makes both the expiry scan and the submit loop skip it, so a chunk that outlives `ChunkExpireTime` (2 min) is no longer uploaded twice. A stalled in-flight transfer is the transport's job to fail (the 60 s stall budget); once it fails the chunk is released and becomes eligible for resubmission again. `ChunkState.Attempt` stops a stale worker from overwriting the state of the attempt that replaced it