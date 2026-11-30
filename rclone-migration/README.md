# rclone-migration

Direct cloud-storage migration with **rclone**, used as comparison baseline
#2 for SkyFlow (the "no overlay" control group).

Between different clouds rclone has no server-side copy path: every byte is
downloaded to the machine running the script and uploaded again from there.
That single-host bottleneck is exactly what SkyFlow's relay-VM overlay is
designed to avoid, which makes this the natural lower bound to measure
against.

## Requirements

- rclone: `brew install rclone` (macOS) / `sudo apt install rclone` (Linux)
- python3 (only for parsing the result into `result.json`)
- Configured remotes: `rclone config` (e.g. an S3 remote named `s3` and a
  GCS remote named `gcs`)

## Usage

```bash
# S3 -> GCS (or any configured remotes)
./migrate.sh s3:src-bucket/prefix gcs:dst-bucket/prefix

# via environment variables
SRC=s3:src-bucket/prefix DST=gcs:dst-bucket/prefix ./migrate.sh

# no credentials needed: generates ~40 MB of random files and copies
# local dir -> local dir
./migrate.sh --local-demo
```

## Tuning

Environment variables (defaults in parentheses):

| Variable                 | Default | rclone meaning                          |
| ------------------------ | ------- | --------------------------------------- |
| `TRANSFERS`              | 16      | concurrent file transfers               |
| `CHECKERS`               | 32      | concurrent existence checks             |
| `MULTI_THREAD_STREAMS`   | 4       | parallel streams per large file         |
| `S3_UPLOAD_CONCURRENCY`  | 8       | concurrent S3 multipart parts           |
| `S3_CHUNK_SIZE`          | 64M     | S3 multipart chunk size                 |
| `OUT`                    | `result.json` next to the script | report path |

Example: `TRANSFERS=32 MULTI_THREAD_STREAMS=8 ./migrate.sh s3:a gcs:b`

## Output

`result.json` uses the same field names as the skyplane-sim report so the
two are directly comparable:

```json
{
  "tool": "rclone",
  "src": "s3:src-bucket/prefix",
  "dst": "gcs:dst-bucket/prefix",
  "total_bytes": 41943040,
  "elapsed_s": 12,
  "throughput_MBps": 3.4953
}
```

Bytes are parsed from rclone's final `Transferred: X / Y` stats line; if the
log format changes, the script falls back to `rclone size` on the
destination (note: that also counts pre-existing files).

## Comparison protocol

Run all three baselines over the same dataset and endpoints:

1. `rclone-migration/migrate.sh` -> `result.json`
2. `skyplane-sim` -> `report.json` (`--report`)
3. SkyFlow -> throughput measured from client-plugin / data-proxy logs

Compare `throughput_MBps` (MB/s) and `elapsed_s`.
