#!/usr/bin/env bash
# rclone direct cloud-storage migration (SkyFlow comparison baseline #2).
#
# Copies data from SRC to DST with rclone. Between different clouds rclone
# has no server-side copy path, so every byte streams through the machine
# running this script (download + upload on one host) -- that is exactly the
# behaviour we want to contrast with SkyFlow's overlay-proxy architecture.
#
# Usage:
#   ./migrate.sh s3:src-bucket/prefix gcs:dst-bucket/prefix
#   SRC=s3:src-bucket/prefix DST=gcs:dst-bucket/prefix ./migrate.sh
#   ./migrate.sh --local-demo          # no credentials needed, local dir copy
#
# Tunables (env vars): TRANSFERS CHECKERS MULTI_THREAD_STREAMS
#                     S3_UPLOAD_CONCURRENCY S3_CHUNK_SIZE OUT BW_LIMIT
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

TRANSFERS="${TRANSFERS:-16}"
CHECKERS="${CHECKERS:-32}"
MULTI_THREAD_STREAMS="${MULTI_THREAD_STREAMS:-4}"
S3_UPLOAD_CONCURRENCY="${S3_UPLOAD_CONCURRENCY:-8}"
S3_CHUNK_SIZE="${S3_CHUNK_SIZE:-64M}"
# Aggregate bandwidth cap in rclone's own syntax (e.g. 50M). Empty = unlimited.
# rclone counts k/M/G as 1024-based, so "100M" is 100 MiB/s (~104.9 MB/s); the
# report keeps the raw string next to bwlimit_MBps to avoid unit ambiguity.
BW_LIMIT="${BW_LIMIT:-}"
OUT="${OUT:-$SCRIPT_DIR/result.json}"

usage() {
    sed -n '2,16p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
    exit 1
}

SRC="${1:-${SRC:-}}"
DST="${2:-${DST:-}}"

if [[ "${SRC:-}" == "--local-demo" || "${DST:-}" == "--local-demo" || "${1:-}" == "-h" || "${1:-}" == "--help" ]] && [[ "${1:-}" != "" ]]; then
    if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then usage; fi
    SRC=""
fi

# --local-demo: generate random test data under ./demo-data and copy local->local.
if [[ -n "${LOCAL_DEMO:-}" || "${1:-}" == "--local-demo" || "${2:-}" == "--local-demo" ]]; then
    DEMO_DIR="$SCRIPT_DIR/demo-data"
    SRC="$DEMO_DIR/src"
    DST="$DEMO_DIR/dst"
    if [[ ! -d "$SRC" ]]; then
        echo "generating 3 random files (~40 MB total) in $SRC ..." >&2
        mkdir -p "$SRC/sub"
        mkfile 15m "$SRC/a.bin" 2>/dev/null || dd if=/dev/urandom of="$SRC/a.bin" bs=1m count=15 2>/dev/null
        mkfile 15m "$SRC/sub/b.bin" 2>/dev/null || dd if=/dev/urandom of="$SRC/sub/b.bin" bs=1m count=15 2>/dev/null
        mkfile 10m "$SRC/c.bin" 2>/dev/null || dd if=/dev/urandom of="$SRC/c.bin" bs=1m count=10 2>/dev/null
    fi
    shift $([[ "${1:-}" == "--local-demo" ]] && echo 1 || echo 2) || true
fi

[[ -n "$SRC" && -n "$DST" ]] || usage

if ! command -v rclone >/dev/null 2>&1; then
    echo "rclone not found. Install: brew install rclone (macOS) / sudo apt install rclone (Linux)" >&2
    exit 2
fi

# is_remote: rclone remote syntax "name:path" where name is not an existing local dir
is_remote() {
    [[ "$1" =~ ^[A-Za-z0-9_-]+: ]] && [[ ! -e "${1%%:*}" ]]
}

check_remote() {
    local ep="$1"
    if is_remote "$ep"; then
        local name="${ep%%:*}"
        if ! rclone listremotes | grep -qx "$name:"; then
            echo "rclone remote '$name' not configured. Create it first:" >&2
            echo "  rclone config   # add an S3/GCS/etc. remote named '$name'" >&2
            exit 3
        fi
    fi
}
check_remote "$SRC"
check_remote "$DST"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/rclone-migrate.XXXXXX")"
LOG="$WORK_DIR/rclone.log"
echo "copying: $SRC -> $DST (transfers=$TRANSFERS checkers=$CHECKERS)" >&2
[[ -n "$BW_LIMIT" ]] && echo "bwlimit: $BW_LIMIT (aggregate, rclone syntax)" >&2
echo "log: $LOG" >&2

start_ts=$(date +%s)
# Extra flags (e.g. --bwlimit) are appended here: bash 3.2 on macOS aborts on an
# empty "${arr[@]}" under `set -u`, so an optional-argument array is unsafe.
copy_with() {
    rclone copy "$SRC" "$DST" \
        --transfers "$TRANSFERS" \
        --checkers "$CHECKERS" \
        --multi-thread-streams "$MULTI_THREAD_STREAMS" \
        --multi-thread-cutoff 64M \
        --s3-upload-concurrency "$S3_UPLOAD_CONCURRENCY" \
        --s3-chunk-size "$S3_CHUNK_SIZE" \
        --checksum \
        --stats 5s \
        --stats-one-line \
        --log-file "$LOG" \
        --log-level INFO \
        "$@"
}

if [[ -n "$BW_LIMIT" ]]; then
    copy_with --bwlimit "$BW_LIMIT"
else
    copy_with
fi
end_ts=$(date +%s)
elapsed=$((end_ts - start_ts))

# Total bytes: prefer the final "Transferred: X / Y" line in the rclone log,
# fall back to `rclone size` on DST (counts pre-existing files too).
python3 - "$LOG" "$DST" "$SRC" "$elapsed" "$OUT" "$BW_LIMIT" <<'PYEOF'
import json, re, subprocess, sys

log_path, dst, src, elapsed, out = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), sys.argv[5]
bwlimit = sys.argv[6] if len(sys.argv) > 6 else ""

UNITS = {
    "B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15,
    "KIB": 2.0**10, "MIB": 2.0**20, "GIB": 2.0**30, "TIB": 2.0**40, "PIB": 2.0**50,
}

bytes_transferred = None
try:
    with open(log_path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = re.search(r"Transferred:\s+([\d.]+)\s*([A-Za-z]+)\s*/", line)
            if m:
                bytes_transferred = int(float(m.group(1)) * UNITS.get(m.group(2).upper(), 1))
except OSError:
    pass

if bytes_transferred is None:
    try:
        info = json.loads(subprocess.check_output(["rclone", "size", dst, "--json"]))
        bytes_transferred = int(info.get("bytes", 0))
    except Exception:
        bytes_transferred = 0

report = {
    "tool": "rclone",
    "src": src,
    "dst": dst,
    "bwlimit": bwlimit or None,
    "total_bytes": bytes_transferred,
    "elapsed_s": elapsed,
    "throughput_MBps": round(bytes_transferred / elapsed / 1e6, 4) if elapsed > 0 else None,
    "log": log_path,
}
with open(out, "w") as f:
    json.dump(report, f, indent=2)
print(f"done: {bytes_transferred/1e6:.2f} MB in {elapsed}s "
      f"({bytes_transferred/elapsed/1e6 if elapsed else 0:.2f} MB/s) -> {out}", file=sys.stderr)
PYEOF
