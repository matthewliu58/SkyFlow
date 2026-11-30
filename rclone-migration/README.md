# rclone-migration

Direct cloud-storage migration with **rclone**, used as comparison baseline
#2 for SkyFlow (the "no overlay" control group).

Between different clouds rclone has no server-side copy path: every byte is
downloaded to the machine running the script and uploaded again from there.
That single-host bottleneck is exactly what SkyFlow's relay-VM overlay is
designed to avoid, which makes this the natural lower bound to measure
against.

| File         | Purpose                                                      |
| ------------ | ------------------------------------------------------------ |
| `setup.sh`   | Install rclone + python3, create/verify rclone remotes        |
| `migrate.sh` | Run the migration and write `result.json`                     |
| `README.md`  | This document                                                 |

---

## 1. Quick start

```bash
cd rclone-migration

# 1) install tools + verify (safe to re-run)
./setup.sh

# 2) no credentials needed: 40 MB generated locally, local -> local copy
./migrate.sh --local-demo

# 3) configure real remotes, then migrate
./setup.sh --config                     # interactive wizard
./migrate.sh s3:src-bucket/prefix gcs:dst-bucket/prefix
```

`setup.sh` never overwrites existing rclone remotes unless you pass
`--src/--dst` with the same remote name (then it updates the settings).

## 2. What `setup.sh` installs

`./setup.sh` detects the OS, installs whatever is missing, then verifies:

| OS                  | Command used                                          |
| ------------------- | ----------------------------------------------------- |
| macOS               | `brew install rclone python` (requires Homebrew)      |
| Debian / Ubuntu     | `sudo apt-get install -y rclone python3`              |
| RHEL / Fedora       | `sudo dnf install -y rclone python3`                  |

If no package manager is available, install manually:

```bash
# any Linux, official script
curl https://rclone.org/install.sh | sudo bash
# or the static binary
curl -O https://downloads.rclone.org/rclone-current-linux-amd64.zip
```

Both tools are required: `rclone` moves the data, `python3` only parses the
log into `result.json`.

### `setup.sh` options

| Flag                  | Meaning                                                          |
| --------------------- | ---------------------------------------------------------------- |
| *(none)*              | Install missing tools, optionally configure remotes, verify       |
| `--check`             | Verify only — never installs anything, never prompts              |
| `--list`              | Print configured rclone remotes                                   |
| `--config`            | Open the interactive `rclone config` wizard                       |
| `--src <remote:path>` | Remote used as source (with `--src-type`)                        |
| `--dst <remote:path>` | Remote used as destination (with `--dst-type`)                   |
| `--src-type <type>`   | `s3` \| `gcs` \| `azure`                                          |
| `--dst-type <type>`   | `s3` \| `gcs` \| `azure`                                          |
| `-h`, `--help`        | Show usage                                                        |

Exit codes: `0` ok, `1` bad argument, `2` dependency missing, `3` remote
missing / credentials not provided, `4` unsupported OS. Useful in CI:

```bash
./setup.sh --check && ./migrate.sh --local-demo
```

## 3. Configuring remotes

rclone stores remotes in `~/.config/rclone/rclone.conf`
(`%APPDATA%\rclone\rclone.conf` on Windows). A remote is referenced as
`name:path`, e.g. `s3:my-bucket/datasets`.

### 3.1 Interactive (recommended for a one-off)

```bash
./setup.sh --config      # same as: rclone config
```

Typical S3 walkthrough:

```
n) New remote
name> s3
Storage> s3                    (or the number next to "Amazon S3 Compliant")
provider> AWS
env_auth> 1                    (or 0 to type the keys in)
access_key_id> AKIA...
secret_access_key> ****
region> us-east-1
endpoint>                      (leave empty for real AWS)
Edit advanced config> n
Keep this remote> y
q) Quit
```

Repeat with `name> gcs` and `Storage> google cloud storage`, pointing
`service_account_file` at a service-account JSON with
`storage.objects.*` permissions.

### 3.2 Non-interactive (recommended for scripts / CI)

Credentials are read from environment variables — nothing is written to the
shell history or to this repo.

```bash
export AWS_ACCESS_KEY_ID=AKIA...
export AWS_SECRET_ACCESS_KEY=...
export AWS_DEFAULT_REGION=us-east-1
export GOOGLE_APPLICATION_CREDENTIALS=$HOME/keys/gcs-sa.json

./setup.sh \
    --src s3:src-bucket/prefix --src-type s3 \
    --dst gcs:dst-bucket/prefix --dst-type gcs
```

Supported variables per type:

| `--src-type` / `--dst-type` | Required env vars                                   | Optional env vars                                  | rclone backend        |
| --------------------------- | --------------------------------------------------- | -------------------------------------------------- | --------------------- |
| `s3`                        | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`        | `AWS_DEFAULT_REGION`, `AWS_PROVIDER`, `AWS_ENDPOINT`, `AWS_ACL` | `s3` (provider `AWS`) |
| `gcs`                       | `GOOGLE_APPLICATION_CREDENTIALS` (JSON file path)   | `GCP_PROJECT`                                       | `google cloud storage` |
| `azure`                     | `AZURE_STORAGE_ACCOUNT`, `AZURE_STORAGE_KEY`        | —                                                   | `azureblob`           |

Notes:

- S3-compatible stores (MinIO, R2, OSS, B2, ...): also set
  `AWS_ENDPOINT=https://host:9000` and `AWS_PROVIDER=Minio` (or the matching
  provider from `rclone config providers`).
- Azure endpoints use the `azblob:` prefix, e.g.
  `./setup.sh --dst azblob:container/prefix --dst-type azure`.
- GCS remotes are created with `bucket_policy_only=true` (uniform bucket-level
  access). If the bucket is ACL-based, edit the remote with
  `rclone config update gcs bucket_policy_only=false`.
- The remote **name** comes from the endpoint (`s3:...` -> remote `s3`), so
  pick names you also use in `migrate.sh`.

### 3.3 Verifying a remote

```bash
./setup.sh --list                 # configured remotes
rclone lsd s3:                    # list buckets
rclone lsd gcs:
rclone size s3:src-bucket/prefix  # object count + total bytes
```

If `lsd` fails with 403, the key lacks list permissions; `migrate.sh` can
still copy a path it was granted on, but the `rclone size` fallback will
report 0 bytes.

## 4. Running a migration

```bash
# positional arguments
./migrate.sh s3:src-bucket/prefix gcs:dst-bucket/prefix

# via environment variables
SRC=s3:src-bucket/prefix DST=gcs:dst-bucket/prefix ./migrate.sh

# fully offline self-test (~40 MB of random files, local dir -> local dir)
./migrate.sh --local-demo
```

The script checks that `rclone` exists and that every `name:path` endpoint
refers to a configured remote before copying anything.

## 5. Tuning

Environment variables (defaults in parentheses):

| Variable                | Default | rclone meaning                          |
| ----------------------- | ------- | --------------------------------------- |
| `TRANSFERS`             | 16      | concurrent file transfers               |
| `CHECKERS`              | 32      | concurrent existence checks             |
| `MULTI_THREAD_STREAMS`  | 4       | parallel streams per large file         |
| `S3_UPLOAD_CONCURRENCY` | 8       | concurrent S3 multipart parts           |
| `S3_CHUNK_SIZE`         | 64M     | S3 multipart chunk size                 |
| `BW_LIMIT`              | *(unset)* | aggregate `--bwlimit`, e.g. `50M`     |
| `OUT`                   | `result.json` next to the script | report path    |

Example: `TRANSFERS=32 MULTI_THREAD_STREAMS=8 ./migrate.sh s3:a gcs:b`

Set `TRANSFERS` and `MULTI_THREAD_STREAMS` high enough to saturate the host's
uplink — otherwise the baseline looks artificially slow and flatters SkyFlow.

### Rate cap

`BW_LIMIT` is passed straight to `rclone --bwlimit`, which throttles the
**aggregate** of all transfers (not per stream):

```bash
BW_LIMIT=50M ./migrate.sh s3:src-bucket/prefix gcs:dst-bucket/prefix
```

rclone counts `k`/`M`/`G` as 1024-based, so `50M` is 50 MiB/s (~52.4 MB/s). The
report keeps the raw string in `bwlimit` so the unit is never ambiguous. To
compare against skyplane-sim at the same ceiling, pair `BW_LIMIT=50M` with
`--max-rate-mbps 52` (or convert exactly: `X MB/s ≈ X*0.954 M`).

## 6. Output

`result.json` uses the same field names as the skyplane-sim report so the
two are directly comparable:

```json
{
  "tool": "rclone",
  "src": "s3:src-bucket/prefix",
  "dst": "gcs:dst-bucket/prefix",
  "bwlimit": "50M",
  "total_bytes": 41943040,
  "elapsed_s": 12,
  "throughput_MBps": 3.4953
}
```

`bwlimit` echoes `BW_LIMIT` (or `null` when the run was uncapped).

Bytes are parsed from rclone's final `Transferred: X / Y` stats line; if the
log format changes, the script falls back to `rclone size` on the
destination (note: that also counts pre-existing files).

The full rclone log is kept in a temp directory and its path is recorded in
the `log` field; copy it out before `/tmp` is cleaned if you need it.

## 7. Comparison protocol

Run all three baselines over the same dataset and endpoints:

1. `rclone-migration/migrate.sh` -> `result.json`
2. `skyplane-sim` -> `report.json` (`--report`)
3. SkyFlow -> throughput measured from client-plugin / data-proxy logs

Compare `throughput_MBps` (MB/s) and `elapsed_s`.

For a fixed-rate comparison rather than a link-ceiling one, give every tool the
same aggregate cap and quote the cap field from each report (`bwlimit` here,
`max_rate_MBps` in the skyplane-sim report). Remember the unit difference noted
in section 5: rclone `M` is MiB.

## 8. Troubleshooting

| Symptom                                   | Cause / fix                                                        |
| ----------------------------------------- | ------------------------------------------------------------------ |
| `rclone not found` (exit 2)               | run `./setup.sh`; on macOS it needs Homebrew                        |
| `rclone remote 'x' not configured` (exit 3) | the `name:` prefix has no matching remote — `./setup.sh --list`   |
| 403 / AccessDenied                        | key lacks `s3:GetObject` (source) or `storage.objects.create` (dest) |
| GCS: `bucket_policy_only` errors          | `rclone config update gcs bucket_policy_only=false`                 |
| Very low `throughput_MBps`                | raise `TRANSFERS` / `MULTI_THREAD_STREAMS`; check single-host NIC limit |
| `total_bytes` = 0                         | parse fallback hit an empty/denied destination — inspect the `log` field |
| `--local-demo` writes outside tmp          | by design: data lives in `rclone-migration/demo-data/` (delete it afterwards) |
