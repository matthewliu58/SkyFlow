#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-data.sh -- bootstrap a DATA node (data-proxy + data-plane VM).
#
# data-plane and data-proxy are deployed as a pair on every forwarding VM.
# Prepares the shared per-machine base (Go via basic-env.sh, kernel/network
# tuning via trans-optimization.sh), then builds and (re)starts data-proxy and
# data-plane via their module run.sh. Common helpers live in basic-env.sh,
# sourced below.
#
# Usage:
#   ./role-data.sh                          full setup: Go + tuning + services
#   ./role-data.sh --skip-env               skip Go install (already present)
#   ./role-data.sh --skip-tuning            skip trans-optimization.sh
#   ./role-data.sh --control-host URL       point data-plane at a control-plane
#                                           (rewrites data-plane/config.yaml
#                                           control_host before starting)
#   ./role-data.sh --stop                   stop data-proxy and data-plane
#   ./role-data.sh --help                   show this help
#
# Notes:
#   - Auto-install targets Linux VMs (apt). On other systems use --skip-env
#     with Go already installed.
#   - Start order matches control-plane's deploy flow: data-proxy first,
#     then data-plane.
#   - Envoy is not part of this role: it is installed with the control plane
#     (see role-control.sh) and started by control-plane.
#
# Exit codes:
#   0 ok   1 bad argument   2 environment setup failed   3 service failed
# ---------------------------------------------------------------------------
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Shared bootstrap library: log/ok/warn/die, print_usage, ensure_go,
# set_control_host. Sourcing runs nothing.
# shellcheck source=basic-env.sh
source "$ROOT/basic-env.sh"

SKIP_ENV=0
SKIP_TUNING=0
STOP_ONLY=0
CONTROL_HOST=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --skip-env)     SKIP_ENV=1 ;;
        --skip-tuning)  SKIP_TUNING=1 ;;
        --stop)         STOP_ONLY=1 ;;
        --control-host) CONTROL_HOST="${2:-}"; shift
                        [[ -n "$CONTROL_HOST" ]] || die "--control-host needs a URL" 1 ;;
        --help|-h)      print_usage "${BASH_SOURCE[0]}"; exit 0 ;;
        *)              die "unknown argument: $1 (see --help)" 1 ;;
    esac
    shift
done

# ---- stop path: delegate to module run.sh, no environment needed -----------
if [[ $STOP_ONLY -eq 1 ]]; then
    bash "$ROOT/data-proxy/run.sh" --stop
    bash "$ROOT/data-plane/run.sh" --stop
    ok "Data node services stopped"
    exit 0
fi

# ---- shared per-machine base: Go (basic-env.sh) + kernel tuning ------------
# set_control_host / ensure_go / apply_tuning come from basic-env.sh.

ensure_go "$SKIP_ENV"
apply_tuning "$SKIP_TUNING"

if [[ -n "$CONTROL_HOST" ]]; then
    set_control_host "$ROOT/data-plane/config.yaml" "$CONTROL_HOST" "data-plane"
fi

# ---- build + (re)start services via module run.sh --------------------------
# Proxy first (forwarding entry), then plane — same order as the
# control-plane's deployAndAttachVM flow.
log "Starting data-proxy"
bash "$ROOT/data-proxy/run.sh" || die "data-proxy run.sh failed" 3
log "Starting data-plane"
bash "$ROOT/data-plane/run.sh" || die "data-plane run.sh failed" 3

ok "Data node ready (data-proxy :8095, data-plane :8082)"