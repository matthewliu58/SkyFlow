#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-client.sh -- bootstrap a CLIENT node (client-plugin machine).
#
# Installs Go (basic-env.sh) when missing, then builds and (re)starts
# client-plugin via its module run.sh. Common helpers (logging, ensure_go,
# apply_tuning, set_control_host) live in basic-env.sh, sourced below.
#
# Usage:
#   ./role-client.sh                      full setup: Go + client-plugin
#   ./role-client.sh --skip-env           skip Go install (already present)
#   ./role-client.sh --skip-tuning        skip BBR/TCP kernel tuning
#   ./role-client.sh --control-host URL   point the client at a control-plane
#                                         (rewrites client-plugin/config.yaml
#                                         control_host before starting)
#   ./role-client.sh --stop               stop client-plugin
#   ./role-client.sh --help               show this help
#
# Notes:
#   - Auto-install targets Linux VMs (apt). On other systems use --skip-env
#     with Go already installed.
#   - Network tuning (trans-optimization.sh) runs before the service starts;
#     like the deploy flow, a tuning failure never blocks startup.
#   - The client API listens on :8080 (hardcoded in main.go).
#   - Without --control-host the shipped config is used unchanged; upload
#     routing requests go to whatever control_host is configured there.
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
    bash "$ROOT/client-plugin/run.sh" --stop
    ok "Client node service stopped"
    exit 0
fi

# ---- optional: point the client at the control-plane -----------------------
# set_control_host / ensure_go / apply_tuning come from basic-env.sh.

ensure_go "$SKIP_ENV"
apply_tuning "$SKIP_TUNING"

if [[ -n "$CONTROL_HOST" ]]; then
    set_control_host "$ROOT/client-plugin/config.yaml" "$CONTROL_HOST" "client-plugin"
fi

# ---- build + (re)start via module run.sh -----------------------------------
log "Starting client-plugin"
bash "$ROOT/client-plugin/run.sh" || die "client-plugin run.sh failed" 3

ok "Client node ready (API :8080)"