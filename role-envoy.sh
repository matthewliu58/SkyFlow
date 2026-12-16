#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-envoy.sh -- bootstrap an ENVOY node (standalone gateway install).
#
# Prepares the shared per-machine base (Go via basic-env.sh, kernel/network
# tuning via trans-optimization.sh), installs Envoy when missing, and starts
# it with /root/envoy-mini.yaml when no Envoy is running yet.
#
# Envoy is co-located with the control plane by default: role-control.sh
# installs it and control-plane starts and manages it. Use this script when
# Envoy already lives on its own machine (role envoy in machines.conf) or to
# prepare the binary ahead of time (--skip-start).
#
# Usage:
#   ./role-envoy.sh                  full setup: Go + tuning + install + start
#   ./role-envoy.sh --skip-env       skip Go install (already present)
#   ./role-envoy.sh --skip-tuning    skip trans-optimization.sh
#   ./role-envoy.sh --skip-start     install only, do not start Envoy
#   ./role-envoy.sh --help           show this help
#
# Notes:
#   - Auto-install targets Linux VMs (apt). On other systems use --skip-env
#     with Go already installed, and --skip-envoy is implied by the missing
#     /root/envoy check.
#   - The minimal shipped config (/root/envoy-mini.yaml) exposes only the
#     admin port :9901 with empty listeners; the gateway listener on :8090 is
#     rendered by control-plane when Envoy is co-located with it.
#
# Exit codes:
#   0 ok   1 bad argument   2 environment setup failed   3 service failed
# ---------------------------------------------------------------------------
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Shared bootstrap library: log/ok/warn/die, print_usage, ensure_go,
# ensure_envoy, apply_tuning. Sourcing runs nothing.
# shellcheck source=basic-env.sh
source "$ROOT/basic-env.sh"

SKIP_ENV=0
SKIP_TUNING=0
SKIP_START=0
while [[ $# -gt 0 ]]; do
    case "$1" in
        --skip-env)    SKIP_ENV=1 ;;
        --skip-tuning) SKIP_TUNING=1 ;;
        --skip-start)  SKIP_START=1 ;;
        --help|-h)     print_usage "${BASH_SOURCE[0]}"; exit 0 ;;
        *)             die "unknown argument: $1 (see --help)" 1 ;;
    esac
    shift
done

ensure_go "$SKIP_ENV"
apply_tuning "$SKIP_TUNING"
ensure_envoy 0

if [[ $SKIP_START -eq 1 ]]; then
    ok "Envoy installed (--skip-start, not starting)"
    exit 0
fi

if pgrep -x envoy >/dev/null 2>&1; then
    ok "Envoy already running"
    exit 0
fi

log "Starting Envoy with /root/envoy-mini.yaml"
nohup /root/envoy -c /root/envoy-mini.yaml > /root/envoy-nohup.out 2>&1 < /dev/null &
NEW_PID=$!

for _ in 1 2 3 4 5 6 7 8 9 10; do
    kill -0 "$NEW_PID" 2>/dev/null || die "Envoy exited during startup (see /root/envoy-nohup.out)" 3
    if command -v curl >/dev/null 2>&1 && curl -sf --max-time 1 http://127.0.0.1:9901/ready >/dev/null 2>&1; then
        ok "Envoy is up (admin :9901, pid: $NEW_PID)"
        exit 0
    fi
    sleep 1
done

warn "Last lines of /root/envoy-nohup.out:"
tail -n 20 /root/envoy-nohup.out >&2 || true
die "Envoy failed to become ready on :9901" 3
