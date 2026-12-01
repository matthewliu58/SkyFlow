#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-data.sh -- bootstrap a DATA node (relay/gateway VM).
#
# Installs Go (basic-env.sh) and Envoy (install-envoy.sh) when missing, then
# builds and (re)starts data-proxy and data-plane via their module run.sh.
# Common helpers (logging, ensure_go, apply_tuning, set_control_host) live in
# basic-env.sh, sourced below.
#
# Usage:
#   ./role-data.sh                          full setup: Go + Envoy + services
#   ./role-data.sh --skip-env               skip Go install (already present)
#   ./role-data.sh --skip-envoy             skip Envoy install
#   ./role-data.sh --skip-tuning            skip BBR/TCP kernel tuning
#   ./role-data.sh --control-host URL       point data-plane at a control-plane
#                                           (rewrites data-plane/config.yaml
#                                           control_host before starting)
#   ./role-data.sh --stop                   stop data-proxy and data-plane
#   ./role-data.sh --help                   show this help
#
# Notes:
#   - Auto-install targets Linux VMs (apt). On other systems use --skip-env
#     / --skip-envoy with the tools already installed.
#   - Start order matches control-plane's deploy flow: data-proxy first,
#     then data-plane. Envoy is installed but NOT started here.
#   - Network tuning (trans-optimization.sh) runs before the services start;
#     like the deploy flow, a tuning failure never blocks startup.
#   - Envoy binary location follows install-envoy.sh: /root/envoy.
#
# Exit codes:
#   0 ok   1 bad argument   2 environment setup failed   3 service failed
# ---------------------------------------------------------------------------
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Shared bootstrap library: log/ok/warn/die, print_usage, ensure_go,
# apply_tuning, set_control_host. Sourcing runs nothing.
# shellcheck source=basic-env.sh
source "$ROOT/basic-env.sh"

SKIP_ENV=0
SKIP_ENVOY=0
SKIP_TUNING=0
STOP_ONLY=0
CONTROL_HOST=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --skip-env)    SKIP_ENV=1 ;;
        --skip-envoy)  SKIP_ENVOY=1 ;;
        --skip-tuning) SKIP_TUNING=1 ;;
        --stop)        STOP_ONLY=1 ;;
        --control-host) CONTROL_HOST="${2:-}"; shift
                        [[ -n "$CONTROL_HOST" ]] || die "--control-host needs a URL" 1 ;;
        --help|-h)     print_usage "${BASH_SOURCE[0]}"; exit 0 ;;
        *)             die "unknown argument: $1 (see --help)" 1 ;;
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

# ---- Envoy: reuse install-envoy.sh only when actually missing --------------
ensure_envoy() {
    if [[ $SKIP_ENVOY -eq 1 ]]; then
        log "Skipping Envoy install (--skip-envoy)"
        return
    fi
    if [[ -x /root/envoy ]]; then
        ok "Envoy already installed: /root/envoy"
        return
    fi
    [[ "$(uname -s)" == "Linux" ]] || die "Envoy auto-install supports Linux only; use --skip-envoy" 2
    log "Installing Envoy via install-envoy.sh"
    bash "$ROOT/install-envoy.sh" || die "install-envoy.sh failed" 2
    ok "Envoy installed: /root/envoy"
}

# ---- optional: point data-plane at the control-plane -----------------------
# set_control_host / ensure_go / apply_tuning come from basic-env.sh.

ensure_go "$SKIP_ENV"
ensure_envoy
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