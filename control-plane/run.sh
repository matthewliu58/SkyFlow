#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# run.sh -- build and (re)start the control-plane process.
#
# Builds the binary from source, kills any previously running instance, then
# starts the new one in the background and verifies it is actually listening.
#
# The build happens BEFORE the old process is killed, and the binary is
# swapped in via an atomic mv, so a compile failure never takes down a
# running service and a running executable is never overwritten in place
# (ETXTBSY).
#
# Usage:
#   ./run.sh              build, kill old instance (if any), start, verify
#   ./run.sh --no-build   skip the build, restart the existing binary
#   ./run.sh --stop       only kill the running instance, do not start
#   ./run.sh --help       show this help
#
# Notes:
#   - config.yaml, bandwidth-price.json and probe-targets.json must sit next
#     to the binary (all are loaded relative to the executable directory).
#   - The API listens on :8081 (hardcoded in main.go). The embedded etcd also
#     occupies :2379 (client) and :2380 (peer) on this machine.
#   - config.yaml "server_ip" must be an address peers can reach on THIS
#     machine and "data_dir" must be writable; main.go WIPES data_dir on
#     every startup. Startup fails early if the etcd cluster is unreachable.
#   - App logs: log/app.log and log/envoy.log (relative to the module root);
#     stdout/stderr of the background process go to nohup.out.
#
# Exit codes:
#   0 ok   1 bad argument / missing file     2 build failed
#   3 old instance would not die             4 new instance failed to start
# ---------------------------------------------------------------------------
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_NAME="control-plane"
BIN_PATH="$SCRIPT_DIR/$BIN_NAME"
PORT="8081"    # hardcoded in main.go router.Run(":8081")
STOP_WAIT=15   # embedded etcd needs a moment to release 2379/2380 on exit
VERIFY_TRIES=20 # etcd bootstrap + client connect can take several seconds

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

usage() {
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "${BASH_SOURCE[0]}"
    exit 0
}

BUILD=1
STOP_ONLY=0
while [[ $# -gt 0 ]]; do
    case "$1" in
        --no-build) BUILD=0 ;;
        --stop)     STOP_ONLY=1 ;;
        --help|-h)  usage ;;
        *)          die "unknown argument: $1 (see --help)" 1 ;;
    esac
    shift
done

# --stop never needs a fresh binary.
[[ $STOP_ONLY -eq 1 ]] && BUILD=0

cd "$SCRIPT_DIR"

# ---- build (before touching the running instance) --------------------------
if [[ $BUILD -eq 1 ]]; then
    command -v go >/dev/null 2>&1 || die "go toolchain not found in PATH" 2
    log "Building $BIN_NAME"
    # Compile to a temp file, then atomically replace: never write to a
    # possibly-running executable, and never leave a half-written binary.
    TMP_BIN="$SCRIPT_DIR/.$BIN_NAME.build.$$"
    trap 'rm -f "$TMP_BIN"' EXIT
    go build -o "$TMP_BIN" . || die "build failed (old instance left untouched)" 2
    mv -f "$TMP_BIN" "$BIN_PATH"
    trap - EXIT
    ok "Build succeeded: $BIN_PATH"
fi

# ---- kill the old instance -------------------------------------------------
kill_old() {
    local pids
    pids="$(pgrep -x "$BIN_NAME" || true)"
    [[ -n "$pids" ]] || { log "No running $BIN_NAME instance"; return 0; }

    log "Stopping old instance (pid: $(echo "$pids" | tr '\n' ' '))"
    pkill -TERM -x "$BIN_NAME" || true
    local waited=0
    while pgrep -x "$BIN_NAME" >/dev/null 2>&1; do
        if [[ $waited -ge $STOP_WAIT ]]; then
            warn "Still alive after ${STOP_WAIT}s, sending SIGKILL"
            pkill -KILL -x "$BIN_NAME" || true
            sleep 1
            pgrep -x "$BIN_NAME" >/dev/null 2>&1 && die "old instance would not die" 3
            break
        fi
        sleep 1
        waited=$((waited + 1))
    done
    ok "Old instance stopped"
}

kill_old
[[ $STOP_ONLY -eq 1 ]] && { ok "Stopped (--stop, not starting)"; exit 0; }

# ---- start -----------------------------------------------------------------
[[ -x "$BIN_PATH" ]] || die "binary not found: $BIN_PATH (run without --no-build)" 1
for f in config.yaml bandwidth-price.json probe-targets.json; do
    [[ -f "$SCRIPT_DIR/$f" ]] || die "$f missing next to binary: $SCRIPT_DIR" 1
done

log "Starting $BIN_NAME on :$PORT (etcd on :2379/:2380)"
nohup "$BIN_PATH" > "$SCRIPT_DIR/nohup.out" 2>&1 < /dev/null &
NEW_PID=$!
ok "Started in background (pid: $NEW_PID)"

# ---- verify it actually came up --------------------------------------------
# A live pid is not proof of a listening service: main.go returns early on
# config / bandwidth-price / etcd failures, so poll /health until gin is up.
verify() {
    local i
    for ((i = 0; i < VERIFY_TRIES; i++)); do
        kill -0 "$NEW_PID" 2>/dev/null || return 1
        if command -v curl >/dev/null 2>&1; then
            if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/health"; then
                # Guard against a foreign listener: if another process already
                # owns the port, curl succeeds while OUR process dies on bind.
                # Give the new process a moment, then require it to be alive.
                sleep 1
                kill -0 "$NEW_PID" 2>/dev/null && return 0
                return 1
            fi
        else
            # No curl: fall back to "process still alive after grace period".
            [[ $i -lt 5 ]] || return 0
        fi
        sleep 1
    done
    return 1
}

if verify; then
    ok "Service is up on :$PORT (logs: log/app.log, stdout: nohup.out)"
else
    warn "Last lines of nohup.out:"
    tail -n 20 "$SCRIPT_DIR/nohup.out" >&2 || true
    warn "Last lines of log/app.log:"
    tail -n 20 "$SCRIPT_DIR/log/app.log" >&2 || true
    die "process failed to start or is not listening on :$PORT (check server_ip/data_dir in config.yaml)" 4
fi