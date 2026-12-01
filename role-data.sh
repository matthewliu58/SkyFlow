#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# role-data.sh -- bootstrap a DATA node (relay/gateway VM).
#
# Installs Go (basic-env.sh) and Envoy (install-envoy.sh) when missing, then
# builds and (re)starts data-proxy and data-plane via their module run.sh.
# Existing scripts are reused as-is; this file only orchestrates them.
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

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

usage() {
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "${BASH_SOURCE[0]}"
    exit 0
}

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
        --help|-h)     usage ;;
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
set_control_host() {
    local file="$1" url="$2"
    [[ -f "$file" ]] || die "config not found: $file" 1
    awk -v url="$url" '
        /^control_host:/ { print "control_host: \"" url "\""; done = 1; next }
        { print }
        END { if (!done) print "control_host: \"" url "\"" }
    ' "$file" > "$file.tmp" && mv "$file.tmp" "$file"
    ok "data-plane control_host -> $url"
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
ensure_envoy
apply_tuning

if [[ -n "$CONTROL_HOST" ]]; then
    set_control_host "$ROOT/data-plane/config.yaml" "$CONTROL_HOST"
fi

# ---- build + (re)start services via module run.sh --------------------------
# Proxy first (forwarding entry), then plane — same order as the
# control-plane's deployAndAttachVM flow.
log "Starting data-proxy"
bash "$ROOT/data-proxy/run.sh" || die "data-proxy run.sh failed" 3
log "Starting data-plane"
bash "$ROOT/data-plane/run.sh" || die "data-plane run.sh failed" 3

ok "Data node ready (data-proxy :8095, data-plane :8082)"