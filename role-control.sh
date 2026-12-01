#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-control.sh -- bootstrap a CONTROL node (control-plane VM).
#
# Installs Go (basic-env.sh) when missing, then builds and (re)starts
# control-plane via its module run.sh. Common helpers (logging, ensure_go,
# apply_tuning) live in basic-env.sh, sourced below.
#
# Usage:
#   ./role-control.sh                     full setup: Go + control-plane
#   ./role-control.sh --skip-env          skip Go install (already present)
#   ./role-control.sh --skip-tuning       skip BBR/TCP kernel tuning
#   ./role-control.sh --server-ip IP      render config.yaml for THIS machine
#                                         (server_ip, server_list, node.ip.public)
#   ./role-control.sh --stop              stop control-plane
#   ./role-control.sh --help              show this help
#
# Notes:
#   - Auto-install targets Linux VMs (apt). On other systems use --skip-env
#     with Go already installed.
#   - Network tuning (trans-optimization.sh) runs before the service starts;
#     like the deploy flow, a tuning failure never blocks startup.
#   - control-plane embeds etcd (:2379/:2380) and serves the API on :8081.
#     config.yaml server_ip must be reachable on THIS machine and data_dir
#     must be writable; main.go WIPES data_dir on every startup. Without
#     --server-ip the shipped config is used unchanged (preflight prints it).
#   - Envoy is started by control-plane itself (envoy-manager), using the
#     envoy_path from config.yaml; install it first if this node also needs
#     the gateway (see install-envoy.sh).
#
# Exit codes:
#   0 ok   1 bad argument   2 environment setup failed   3 service failed
# ---------------------------------------------------------------------------
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CFG="$ROOT/control-plane/config.yaml"

# Shared bootstrap library: log/ok/warn/die, print_usage, ensure_go,
# apply_tuning. Sourcing runs nothing.
# shellcheck source=basic-env.sh
source "$ROOT/basic-env.sh"

SKIP_ENV=0
SKIP_TUNING=0
STOP_ONLY=0
SERVER_IP=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --skip-env)  SKIP_ENV=1 ;;
        --skip-tuning) SKIP_TUNING=1 ;;
        --stop)      STOP_ONLY=1 ;;
        --server-ip) SERVER_IP="${2:-}"; shift
                     [[ -n "$SERVER_IP" ]] || die "--server-ip needs an IP" 1 ;;
        --help|-h)   print_usage "${BASH_SOURCE[0]}"; exit 0 ;;
        *)           die "unknown argument: $1 (see --help)" 1 ;;
    esac
    shift
done

# ---- stop path: delegate to module run.sh, no environment needed -----------
if [[ $STOP_ONLY -eq 1 ]]; then
    bash "$ROOT/control-plane/run.sh" --stop
    ok "Control node service stopped"
    exit 0
fi

# ---- optional: render config.yaml for this machine -------------------------
render_server_ip() {
    local ip="$1"
    [[ -f "$CFG" ]] || die "config not found: $CFG" 1
    # Single-node cluster rendering: server_ip, one server_list entry and
    # node.ip.public all become this machine's IP. Multi-node clusters must
    # edit server_list manually afterwards.
    awk -v ip="$ip" '
        /^server_ip:/ { print "server_ip: \"" ip "\""; next }
        /^server_list:/ {
            print "server_list:"
            print "  - \"" ip "\""
            inlist = 1; next
        }
        inlist {
            if ($0 ~ /^[[:space:]]*-[[:space:]]/) next
            inlist = 0
        }
        /^node:/ { innode = 1 }
        innode && /^[[:space:]]+ip:/ { inip = 1; print; next }
        inip && /^[[:space:]]+public:/ {
            sub(/public:.*/, "public: \"" ip "\"")
            print; inip = 0; innode = 0; next
        }
        { print }
    ' "$CFG" > "$CFG.tmp" && mv "$CFG.tmp" "$CFG"
    ok "config.yaml rendered for $ip (single-node cluster)"
}

# ---- kernel/network tuning comes from basic-env.sh (apply_tuning) ----------

ensure_go "$SKIP_ENV"
apply_tuning "$SKIP_TUNING"

[[ -f "$CFG" ]] || die "config not found: $CFG" 1
if [[ -n "$SERVER_IP" ]]; then
    render_server_ip "$SERVER_IP"
else
    warn "Using shipped config unchanged; verify these match THIS machine:"
    grep -E '^(server_ip|data_dir):' "$CFG" >&2 || true
fi

# ---- build + (re)start via module run.sh -----------------------------------
log "Starting control-plane"
bash "$ROOT/control-plane/run.sh" || die "control-plane run.sh failed" 3

ok "Control node ready (API :8081, etcd :2379/:2380)"