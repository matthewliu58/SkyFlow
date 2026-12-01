#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-control.sh -- bootstrap a CONTROL node (control-plane VM).
#
# Installs Go (basic-env.sh) when missing, then builds and (re)starts
# control-plane via its module run.sh. Existing scripts are reused as-is;
# this file only orchestrates them.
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

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

usage() {
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "${BASH_SOURCE[0]}"
    exit 0
}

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
        --help|-h)   usage ;;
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

# ---- Go: reuse basic-env.sh only when actually missing ---------------------
ensure_go() {
    if command -v go >/dev/null 2>&1; then
        ok "Go already available: $(go version)"
        return
    fi
    if [[ -x /usr/local/go/bin/go ]]; then
        export PATH="$PATH:/usr/local/go/bin"
        ok "Go found at /usr/local/go: $(go version)"
        return
    fi
    [[ $SKIP_ENV -eq 0 ]] || die "--skip-env given but Go not found in PATH" 2
    [[ "$(uname -s)" == "Linux" ]] || die "Go auto-install supports Linux only; install Go manually or use --skip-env" 2
    log "Installing Go via basic-env.sh"
    bash "$ROOT/basic-env.sh" || die "basic-env.sh failed" 2
    # Child exports do not propagate; activate Go for this process as well.
    export GOROOT=/usr/local/go GOPATH="$HOME/go"
    export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin"
    command -v go >/dev/null 2>&1 || die "Go still not found after basic-env.sh" 2
    ok "Go installed: $(go version)"
}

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

# ---- kernel/network tuning: reuse trans-optimization.sh --------------------
# Same semantics as the control-plane deploy flow: BBR tuning is a bonus,
# failure never blocks service startup. Linux only; needs root (writes
# /etc/sysctl.d and /etc/security/limits.conf).
apply_tuning() {
    if [[ $SKIP_TUNING -eq 1 ]]; then
        log "Skipping network tuning (--skip-tuning)"
        return
    fi
    if [[ "$(uname -s)" != "Linux" ]]; then
        log "Skipping network tuning (Linux only)"
        return
    fi
    log "Applying BBR/TCP tuning via trans-optimization.sh"
    if [[ $EUID -eq 0 ]]; then
        bash "$ROOT/trans-optimization.sh" || warn "tuning failed (continuing)"
    else
        sudo bash "$ROOT/trans-optimization.sh" || warn "tuning failed (continuing)"
    fi
}

ensure_go
apply_tuning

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