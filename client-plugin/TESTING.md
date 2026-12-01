# client-plugin: End-to-End Test Cases

Manual acceptance runbook for transfers that touch real storage. Every case is
written as **preconditions -> action -> expected result -> failure modes**, and
every data case must end with a byte-level integrity check (`sha256sum`).

Automated package tests (`go test -race ./...`) are separate and are covered in
[README.md](README.md#testing). This document only covers cases that need a live
client process and a live bucket.

---

## Conventions

| Symbol | Meaning |
|---|---|
| `<CLIENT_IP>` | Host running client-plugin (use `127.0.0.1` when testing locally) |
| `<LOCAL_BASE_DIR>` | `local_base_dir` from `config.yaml`, e.g. `/root/storage` |
| `<BUCKET>` | Object storage bucket name, e.g. `skyflow-demo-bucket` (never a real bucket) |
| `<REGION>` | Storage region, e.g. `sgp1` |
| `<ENDPOINT>` | Storage endpoint without scheme, e.g. `sgp1.vultrobjects.com` |

Rules that apply to every case:

1. `file.file_name` is a path **relative to `local_base_dir`**. Never pass an
   absolute path or `~/...`: it is joined with `local_base_dir` and will fail to
   open.
2. `file.new_file_name` is the object key written to the destination bucket.
3. `file.file_length: 0` means "the whole file".
4. Credentials in this document are placeholders. **Never commit a payload that
   contains real keys**; keep `payload.json` out of git (or delete it after use).
5. client-plugin only listens on `:8080` (hardcoded). `port` in `config.yaml` is
   informational.
6. All samples use fake values: bucket `skyflow-demo-bucket`, keys
   `AKIAIOSFODNN7EXAMPLE` / `wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`, trace ID
   `abc12`, host `127.0.0.1`. Never paste a working key pair into this file.

---

## Case 1: Direct upload, local disk -> Vultr Object Storage (S3)

Covers `POST /api/v1/client/upload` in direct mode: client-plugin signs and sends
the chunks itself with the AWS SDK. No data-proxy and no Envoy relay are
involved, so this case isolates the SDK path from the forwarding path.

```
local file --chunks 128 MiB--> client-plugin (:8080) --PutObject https--> bucket/<key>
```

### 1.1 Preconditions

Client process is up (a `404` on `GET /` is the expected answer, the client only
serves `POST` routes):

```bash
cd <CLIENT_REPO>/client-plugin
./run.sh
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/   # expect 404
```

Test file exists in `local_base_dir` and its hash is recorded (1 GiB, matching the
default chunking for this size):

```bash
head -c 1073741824 /dev/urandom > <LOCAL_BASE_DIR>/test_1g.bin
ls -l <LOCAL_BASE_DIR>/test_1g.bin
sha256sum <LOCAL_BASE_DIR>/test_1g.bin | tee /tmp/src.sha256
```

Bucket is reachable at the endpoint and region you are about to use. `200` or
`403` means the bucket exists (`403` is normal for private buckets), `404` means
wrong bucket name or wrong region:

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://<ENDPOINT>/<BUCKET>/
```

### 1.2 Payload

`payload.json` (Vultr example; credentials redacted):

```json
{
  "user": { "username": "admin", "priority": 1 },
  "file": {
    "file_name": "test_1g.bin",
    "file_start": 0,
    "file_length": 0,
    "new_file_name": "demo/test_1g.bin"
  },
  "source": { "type": "local-disk" },
  "dest": {
    "type": "s3-cloud",
    "interface": {
      "bucketName": "<BUCKET>",
      "region": "<REGION>",
      "accessKey": "<ACCESS_KEY>",
      "secretKey": "<SECRET_KEY>",
      "endpoint": "https://<ENDPOINT>",
      "usePathStyle": true
    }
  }
}
```

Field notes for S3-compatible storage:

| Field | Rule |
|---|---|
| `endpoint` | Must include the scheme (`https://...`); it drives the request host |
| `region` | Only feeds the signature's credential scope; a wrong value yields `403`, not `404`. Keep it equal to the endpoint region, fall back to `US` if the backend rejects the scope |
| `usePathStyle` | `true` -> `https://<ENDPOINT>/<BUCKET>/<KEY>`; `false` -> `https://<BUCKET>.<ENDPOINT>/<KEY>` |
| `file_name` | Relative to `local_base_dir` |

Fully filled-in example. **Every value below is fake on purpose** — copying it
as-is will authenticate with a dead key and fail, which is exactly what we want
for a shared document:

```json
{
  "user": { "username": "admin", "priority": 1 },
  "file": {
    "file_name": "test_1g.bin",
    "file_start": 0,
    "file_length": 0,
    "new_file_name": "demo/test_1g.bin"
  },
  "source": { "type": "local-disk" },
  "dest": {
    "type": "s3-cloud",
    "interface": {
      "bucketName": "skyflow-demo-bucket",
      "region": "sgp1",
      "accessKey": "AKIAIOSFODNN7EXAMPLE",
      "secretKey": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
      "endpoint": "https://sgp1.vultrobjects.com",
      "usePathStyle": true
    }
  }
}
```

Fake credentials follow the well-known AWS documentation pair
(`AKIAIOSFODNN7EXAMPLE` / `wJalrXUtnFEMI/...EXAMPLEKEY`), so nobody mistakes them
for a live secret. Bucket names in examples are `skyflow-demo-bucket`.

Sanity-check the JSON before sending (catches trailing commas and smart quotes):

```bash
python3 -m json.tool payload.json > /dev/null && echo "JSON OK"
```

### 1.3 Trigger

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/client/upload \
  -H 'Content-Type: application/json' \
  --data-binary @payload.json
echo
```

Expected response:

```json
{"message":"upload by client success","file_name":"test_1g.bin","object_name":"demo/test_1g.bin"}
```

Expected log sequence in `log/app.log` (1 GiB splits into 8 chunks of 128 MiB):

```
UploadDirectUpload ... index=0..7
Uploading data to S3 (in-memory mode, no local file) objectName=demo/test_1g.bin.part.0000N
In-memory upload success
Chunk transfer success
```

Intermediate objects `demo/test_1g.bin.part.00000` ... `.00007` are uploaded
first, then composed into `demo/test_1g.bin`, and the parts are deleted.

Sample log excerpt (trace ID, bucket and timings are illustrative):

```text
time=2026-01-01T00:00:00.001Z level=INFO source=/root/SkyFlow/client-plugin/upload/client.go:17 msg=UploadDirectUpload pre=abc12 index=0
time=2026-01-01T00:00:00.002Z level=INFO source=/root/SkyFlow/client-plugin/upload/s3-client/upload-client.go:65 msg=UploadToS3byClient pre=abc12
time=2026-01-01T00:00:00.002Z level=INFO source=/root/SkyFlow/client-plugin/upload/s3-client/upload-client.go:76 msg="Uploading data to S3 (in-memory mode, no local file)" pre=abc12 bucketName=skyflow-demo-bucket objectName=demo/test_1g.bin.part.00000
time=2026-01-01T00:00:04.500Z level=INFO source=/root/SkyFlow/client-plugin/upload/s3-client/upload-client.go:149 msg="In-memory upload success" pre=abc12 bucketName=skyflow-demo-bucket objectName=demo/test_1g.bin.part.00000
time=2026-01-01T00:00:04.501Z level=INFO source=/root/SkyFlow/client-plugin/upload/client.go:116 msg="Chunk transfer success" pre=abc12 index=0
time=2026-01-01T00:00:38.900Z level=INFO source=/root/SkyFlow/client-plugin/api/upload-handler.go:95 msg="V2ClientUploadHandler success" requestID=abc12 fileName=test_1g.bin objectName=demo/test_1g.bin
```

What to scan for: exactly 8 `UploadDirectUpload` entries (index `0`..`7`), one
`In-memory upload success` per part, and no `chunk transfer failed`.

### 1.4 Verification: end-to-end integrity with `sha256sum`

The important part: **do not compare `ETag` with `md5sum`**. A composed object's
ETag is a multipart form (`<md5-of-part-md5s>-8`), which never equals the file
hash. Download the object and hash it instead.

`s3cmd` (configuration can be passed inline, no file needed on new versions):

```bash
s3cmd --access_key=<ACCESS_KEY> --secret_key=<SECRET_KEY> \
      --host-base=<ENDPOINT> --host-bucket='%(bucket)s.<ENDPOINT>' \
      get s3://<BUCKET>/demo/test_1g.bin /tmp/check.bin --force
```

Alternative without s3cmd (environment variables, no config file):

```bash
export AWS_ACCESS_KEY_ID=<ACCESS_KEY>
export AWS_SECRET_ACCESS_KEY=<SECRET_KEY>
export AWS_DEFAULT_REGION=<REGION>
aws --endpoint-url https://<ENDPOINT> s3 cp s3://<BUCKET>/demo/test_1g.bin /tmp/check.bin

# object size only, without downloading
aws --endpoint-url https://<ENDPOINT> s3api head-object \
  --bucket <BUCKET> --key demo/test_1g.bin --query ContentLength --output text
```

Compare hashes (make sure `/tmp` has room for the whole object):

```bash
sha256sum /tmp/check.bin <LOCAL_BASE_DIR>/test_1g.bin
```

Machine-checkable one-liner, exits non-zero on mismatch:

```bash
A=$(sha256sum <LOCAL_BASE_DIR>/test_1g.bin | awk '{print $1}')
B=$(sha256sum /tmp/check.bin | awk '{print $1}')
[ "$A" = "$B" ] && echo "PASS: hashes match" || { echo "FAIL: $A != $B"; exit 1; }
```

Also confirm the size matches exactly and no part objects survived:

```bash
ls -l /tmp/check.bin
s3cmd --access_key=<ACCESS_KEY> --secret_key=<SECRET_KEY> \
      --host-base=<ENDPOINT> --host-bucket='%(bucket)s.<ENDPOINT>' \
      ls s3://<BUCKET>/demo/
```

Sample outputs (one object, no `.part.*`):

```text
$ sha256sum /tmp/check.bin /root/storage/test_1g.bin
9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08  /tmp/check.bin
9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08  /root/storage/test_1g.bin

$ s3cmd ls s3://skyflow-demo-bucket/demo/
2026-01-01 00:00      1073741824  s3://skyflow-demo-bucket/demo/test_1g.bin

$ aws --endpoint-url https://sgp1.vultrobjects.com s3api head-object \
      --bucket skyflow-demo-bucket --key demo/test_1g.bin
{
    "AcceptRanges": "bytes",
    "ContentLength": 1073741824,
    "ContentType": "application/octet-stream",
    "ETag": "\"d41d8cd98f00b204e9800998ecf8427e-8\"",
    "LastModified": "2026-01-01T00:00:38+00:00"
}
```

The trailing `-8` in `ETag` means "8 parts composed" — proof the object came from
the chunked path, and proof that comparing `ETag` with `sha256sum` is meaningless
here (the hash above is what counts).

Pass criteria:

- [ ] HTTP 200 with `"upload by client success"`
- [ ] `sha256sum` of the downloaded object equals the local file
- [ ] object size equals the local file size, byte for byte
- [ ] no `demo/test_1g.bin.part.*` left in the bucket

### 1.5 Failure modes

| Symptom | Cause | Fix |
|---|---|---|
| `404 ... NoSuchBucket` | bucket name typo, or bucket lives in another region | match `bucketName` and `endpoint`/`region` to the console |
| `403 SignatureDoesNotMatch` / `InvalidAccessKeyId` | wrong key pair, or signature scope rejected | recheck keys; try `"region": "US"` |
| `403 AccessDenied` on `PutObject` | key pair lacks write permission on the bucket | reissue the key in the storage console |
| `context deadline exceeded` / `request canceled` | the 30 s HTTP timeout in `s3-client/upload-client.go` versus 128 MiB chunks: requires > ~4.3 MB/s | raise the timeout or shrink the chunk size (see Known Limitations) |
| `open ...: no such file or directory` | `file_name` was absolute or included `~/` | make it relative to `local_base_dir` |
| `local_base_dir not usable` at startup | directory missing/unwritable | fix `config.yaml`; startup is fail-fast by design |
| leftover `*.part.0000N` | compose delete failed (logged as `Warn` only) | delete them manually with `s3cmd del` |
| `400 Failed to parse request body` | malformed JSON | run `python3 -m json.tool payload.json` |

Example of a failed run (client response and the storage error that caused it):

```text
$ curl -sS -X POST http://127.0.0.1:8080/api/v1/client/upload \
    -H 'Content-Type: application/json' --data-binary @payload.json | python3 -m json.tool
{
    "error": "upload to service C failed: failed to upload to S3 bucket: operation error S3: PutObject, https response error StatusCode: 404, RequestID: tx000000000000000000001-0000000000-sgp1, HostID: 000000000-sgp1-sg, api error NoSuchBucket: UnknownError"
}

time=2026-01-01T00:00:00.000Z level=ERROR source=/root/SkyFlow/client-plugin/upload/s3-client/upload-client.go:141 msg="Failed to upload to S3 bucket" pre=abc12 bucketName=skyflow-demo-bucket objectName=demo/test_1g.bin.part.00006 err="... api error NoSuchBucket: UnknownError"
time=2026-01-01T00:00:00.000Z level=ERROR source=/root/SkyFlow/client-plugin/upload/upload.go:270 msg="handle task" pre=abc12 worker=0 err="... NoSuchBucket ..."
```

Bare bucket probe returns the storage-side reason directly:

```text
$ curl -s https://sgp1.vultrobjects.com/skyflow-demo-bucket/ | head -10
<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist</Message><BucketName>skyflow-demo-bucket</BucketName><RequestId>tx000000000000000000001-0000000000-sgp1</RequestId></Error>
```

### 1.6 Cleanup

```bash
rm -f /tmp/check.bin
s3cmd --access_key=<ACCESS_KEY> --secret_key=<SECRET_KEY> \
      --host-base=<ENDPOINT> --host-bucket='%(bucket)s.<ENDPOINT>' \
      del s3://<BUCKET>/demo/test_1g.bin
```

---

## Case 2: Proxy upload through a single data-proxy

Covers `POST /api/v1/proxy/upload` with `?hops=` pinning the path, so the
control-plane is skipped entirely (bypass mode). The client no longer signs and
sends to the bucket itself: it hands chunks to a data-proxy, which forwards them.

```
local file --> client (:8080) --> data-proxy (:8095) --https PUT--> bucket/<key>
```

### 2.1 How `hops` is interpreted

```
hops=<ENTRY>:<PORT>[,<MIDDLE>:8090...],<DESTINATION>:443
```

| Position | Meaning |
|---|---|
| `hops[0]` | The host the client connects to, always over **plain HTTP**; the chunk URL is built from it |
| middle hops | Reached by a data-proxy over HTTP; conventionally `:8090` (Envoy) |
| last hop | Final forward; data-proxy rewrites it to `https` + `PUT` unless the request carries `X-Dest-Type: remote-disk` |

Rules that bite:

- **Two hops is the minimum.** client-plugin only connects to `hops[0]`; the first
  data-proxy starts from `x-index` (default `1`), computes `newIndex = 2`, and
  forwards to `hops[1]`. A single-element `hops` returns `503 Forward index out of
  range`.
- **Every element needs `:port`, including the last one.** Otherwise `400 Invalid
  target hop format`.
- **No scheme inside `hops`** — elements are `host:port` only.
- **The last hop's port is dial-only.** data-proxy builds
  `https://<lastHopHost><path>`, so for cloud storage it must be `443`.
- `&rate=<Mbps>` is optional and currently inert (the master switch is off).

### 2.2 Preconditions

data-proxy is running and healthy, and the client can reach it:

```bash
curl -s -o /dev/null -w '%{http_code}\n' http://<DATA_PROXY_IP>:8095/health   # expect 200
```

data-proxy can reach the storage endpoint on `:443`. The test file and its hash
from [1.1](#11-preconditions) are unchanged.

### 2.3 Payload

The payload is **identical to 1.2**: proxy and direct mode share the same
`UploadStruct`, only the endpoint URL differs. Keep `dest.interface` complete —
`endpoint`, `region` and the keys are still used by the signature and by the
compose step. Save it as `payload-proxy.json`:

```json
{
  "user": { "username": "admin", "priority": 1 },
  "file": {
    "file_name": "test_1g.bin",
    "file_start": 0,
    "file_length": 0,
    "new_file_name": "demo/test_1g.bin"
  },
  "source": { "type": "local-disk" },
  "dest": {
    "type": "s3-cloud",
    "interface": {
      "bucketName": "skyflow-demo-bucket",
      "region": "sgp1",
      "accessKey": "AKIAIOSFODNN7EXAMPLE",
      "secretKey": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
      "endpoint": "https://sgp1.vultrobjects.com",
      "usePathStyle": true
    }
  }
}
```

### 2.4 Trigger

```bash
curl -sS -X POST \
  'http://127.0.0.1:8080/api/v1/proxy/upload?hops=203.0.113.10:8095,sgp1.vultrobjects.com:443' \
  -H 'Content-Type: application/json' \
  --data-binary @payload-proxy.json
echo
```

(`203.0.113.10` is RFC 5737 documentation address space — replace it with your
data-proxy's public IP.)

Expected response:

```json
{"message":"upload by proxy success","file_name":"test_1g.bin","object_name":"demo/test_1g.bin"}
```

Sample logs on the client:

```text
... level=INFO source=.../upload/s3/upload.go:68 msg="UploadToS3byProxy start" pre=abc12 hops=203.0.113.10:8095,sgp1.vultrobjects.com:443
... level=INFO source=.../upload/s3/upload.go:106 msg="upload url" pre=abc12 url=http://203.0.113.10:8095/skyflow-demo-bucket/demo/test_1g.bin.part.00000
```

Sample logs on the data-proxy (`<DATA_PROXY>/log/app.log`):

```text
... level=INFO msg="Received request" hops=[203.0.113.10:8095 sgp1.vultrobjects.com:443] current_index=1 method=PUT path=/skyflow-demo-bucket/demo/test_1g.bin.part.00000
... level=INFO msg="Forwarding to target" target_url=https://sgp1.vultrobjects.com/skyflow-demo-bucket/demo/test_1g.bin.part.00000
... level=INFO msg="Request completed" target_hop=sgp1.vultrobjects.com:443 status=200 protocol=https
```

### 2.5 Verification

Same as [1.4](#14-verification-end-to-end-integrity-with-sha256sum): download the
object and compare `sha256sum` against the local file. One caveat specific to
proxy mode:

> The **compose step runs on the client, straight to `endpoint`** — it does not go
> through the data-proxy. If the client cannot reach `https://<ENDPOINT>:443`, all
> chunks upload fine but the final `demo/test_1g.bin` never appears, and
> `demo/test_1g.bin.part.*` stay behind.

That failure looks like this:

```text
$ s3cmd ... ls s3://skyflow-demo-bucket/demo/
2026-01-01 00:00      134217728  s3://skyflow-demo-bucket/demo/test_1g.bin.part.00000
... (8 parts, no demo/test_1g.bin)
```

### 2.6 Failure modes

| Symptom | Cause | Fix |
|---|---|---|
| `400 Invalid target hop format` | a hop has no `:port`, usually the destination | write `<endpoint>:443` |
| `503 Forward index out of range` | `hops` has only one element | list entry **and** destination |
| `502/503 Failed to forward request` | data-proxy cannot dial the destination | check egress, DNS and `:443` |
| `403 SignatureDoesNotMatch` | the hand-rolled signer in `s3/upload.go` signs the last hop's host plus `region` | keep the last hop host equal to `dest.interface.endpoint` host; region must match |
| parts uploaded, no final object | compose runs client-side and the client cannot reach the endpoint | allow client egress to `<ENDPOINT>:443` |
| request hangs | relay buffering or stalled connection | look for `Forwarding to target` without a matching `Request completed` |

---

## Case 3: Proxy upload through an Envoy relay

One relay node in the middle: the client talks to the relay's Envoy, Envoy picks a
local data-proxy, and that data-proxy forwards to storage.

```
client (:8080) --http--> relay Envoy (:8090) --http--> relay data-proxy (:8095) --https PUT--> bucket/<key>
```

### 3.1 Preconditions

Envoy is up and has at least one healthy backend:

```bash
curl -s -o /dev/null -w '%{http_code}\n' http://<RELAY_IP>:8090/health   # expect 200
```

A `503` here with `no healthy upstream` means the backend list is empty. Register
data-proxies through the control-plane (port `8081`), which then hot-reloads the
relay's Envoy via its admin port `9901`:

```bash
curl -X POST http://<CONTROL_IP>:8081/envoy/cfg/setTargetIps \
  -H 'Action: add' -H 'Content-Type: application/json' \
  -d '[{"ip":"<DATA_PROXY_IP>","port":8095}]'
```

### 3.2 Trigger

Only `hops[0]` changes relative to Case 2:

```bash
curl -sS -X POST \
  'http://127.0.0.1:8080/api/v1/proxy/upload?hops=198.51.100.7:8090,sgp1.vultrobjects.com:443' \
  -H 'Content-Type: application/json' \
  --data-binary @payload-proxy.json
echo
```

Expected response: same as 2.4 (`upload by proxy success`).

Sample logs:

```text
# client
... msg="upload url" url=http://198.51.100.7:8090/skyflow-demo-bucket/demo/test_1g.bin.part.00000

# relay data-proxy
... msg="Received request" hops=[198.51.100.7:8090 sgp1.vultrobjects.com:443] current_index=1 method=PUT
... msg="Forwarding to target" target_url=https://sgp1.vultrobjects.com/skyflow-demo-bucket/demo/test_1g.bin.part.00000
... msg="Request completed" target_hop=sgp1.vultrobjects.com:443 status=200 protocol=https
```

Expect **no** `current_index=2` line: Envoy is transparent, so the relay's
data-proxy still sees `x-index: 1` and jumps straight to `hops[1]`. The relay's own
address in `hops[0]` exists only for the client's URL and the signature host.

### 3.3 Chaining more relays

Each extra relay is one more middle hop, always on `8090`:

```bash
'...?hops=<RELAY_A_IP>:8090,<RELAY_B_IP>:8090,<ENDPOINT>:443'
```

data-proxy increments `x-index` on every forward (`1 -> 2 -> 3`), so each node
consumes the next element. `host:port` stays mandatory for every element.

### 3.4 Verification

Identical to [1.4](#14-verification-end-to-end-integrity-with-sha256sum), including
the client-side compose caveat from 2.5.

### 3.5 Failure modes

| Symptom | Cause | Fix |
|---|---|---|
| `503 no healthy upstream` (plain text from Envoy) | backend list empty or all unhealthy | register `IP:8095`; check data-proxy `/health` |
| `503` plus `Forward index out of range` in relay log | `hops` truncated to one element | include the destination |
| relay log shows `current_index=2` on the first request | a stale `x-index` header was injected upstream | nothing between client and data-proxy may rewrite `x-index` |
| `Connection refused` on `:8090` | Envoy not running / wrong port | `curl :8090/health`; check the Envoy listener |
| `403 SignatureDoesNotMatch` | last hop host differs from `dest.interface.endpoint` host | keep both identical |

---

## Planned cases

To be filled in as the pipeline is validated, in this order:

- **Case 4**: multi-VM fan-out via `/api/v1/proxy/largefile/upload`
  (`{"vms":[{ip,weight}], "upload":{...}}`)
- **Case 5**: rate limiting once `upload.RateLimitEnabled` is flipped to `true`
  (`?rate=<Mbps>`, measure effective throughput)
- **Case 6**: failure recovery: kill a data-proxy mid-transfer, verify parts are
  re-sent and the final object is still byte-identical
- **Case 7**: reverse direction, bucket -> local disk, validated with `sha256sum`
  in the opposite direction
- **Case 8**: objects > 5 GiB (blocked by the client-side compose limit today)
