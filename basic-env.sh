#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# basic-env.sh -- shared bootstrap library AND standalone installer.
#
# Two modes:
#   1. Sourced (`. basic-env.sh` / `source basic-env.sh`): defines the common
#      helpers below WITHOUT running anything. Role scripts source this file
#      instead of keeping private copies of Go install / tuning / logging.
#   2. Executed (`bash basic-env.sh`): full machine bootstrap -- Vultr UFW
#      disable, apt toolchain (git etc.), Go install and env activation.
#
# Shared functions provided to sourcing scripts:
#   log / ok / warn / die          colored console helpers
#   print_usage FILE               print the leading comment block of FILE
#   disable_ufw_on_vultr           Vultr-only firewall disable (no-op elsewhere)
#   activate_go_env                export GOROOT/GOPATH/PATH for /usr/local/go
#   install_basic_tools            apt update/upgrade + git/vim/wget/build tools
#   install_go                     download + unpack Go, persist env in bashrc
#   ensure_go [skip]               reuse Go if present, else install (skip=1
#                                  forbids installing); Linux-only install
#   ensure_envoy [skip]            reuse /root/envoy if present, else run
#                                  install-envoy.sh (skip=1 forbids installing)
#   apply_tuning [skip]            run trans-optimization.sh (BBR/TCP tuning);
#                                  Linux-only, non-fatal, skip=1 skips it
#   set_control_host FILE URL TAG  rewrite control_host in a module config.yaml
#
# Auto-install targets Linux VMs (apt). Sourcing on other platforms is safe:
# nothing runs until a function is called.
# ---------------------------------------------------------------------------

# Repo root (this file's directory), resolved at source time so library
# functions can locate sibling scripts regardless of the caller's cwd.
SKYFLOW_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

GO_VERSION="1.21.3"
GO_TAR="go${GO_VERSION}.linux-amd64.tar.gz"
GO_URL="https://dl.google.com/go/${GO_TAR}"

# ---------------------------- console helpers ------------------------------
log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

# print_usage FILE -- dump the leading comment header (help text) of a script.
print_usage() {
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "$1"
}

# ------------------------- machine-level helpers ---------------------------
# Vultr images ship UFW enabled, which blocks the overlay ports; disable it
# there only. Elsewhere this is a no-op.
disable_ufw_on_vultr() {
    if sudo dmidecode -s system-manufacturer 2>/dev/null | grep -qi "vultr"; then
        log "Vultr machine detected, disabling UFW firewall..."
        sudo ufw disable
        sudo systemctl stop ufw
        sudo systemctl disable ufw
    else
        log "Not Vultr machine, skip UFW disable"
    fi
}

# Activate Go for the CURRENT process (child exports do not propagate).
activate_go_env() {
    export GOROOT=/usr/local/go
    export GOPATH="$HOME/go"
    export PATH="$PATH:$GOROOT/bin:$GOPATH/bin"
}

# apt toolchain: git and friends, plus the tier-1 ops tools.
install_basic_tools() {
    log "Update system"
    sudo apt update && sudo apt upgrade -y

    log "Install basic tools"
    sudo apt install -y git vim wget build-essential ca-certificates libssl-dev pkg-config

    log "Install tier-1 essential tools (curl / htop / tmux)"
    sudo apt install -y curl htop tmux
    log "Verify tier-1 tools installation"
    curl --version | head -n 1
    htop --version
    tmux -V
}

# Download and unpack Go, persist the env in ~/.bashrc, activate it here.
install_go() {
    log "Install Go ${GO_VERSION}"
    if [ -d "/usr/local/go" ]; then
        log "Found existing /usr/local/go, backing up to /usr/local/go.bak"
        sudo mv /usr/local/go /usr/local/go.bak
    fi

    wget -q "${GO_URL}" -O "/tmp/${GO_TAR}"
    sudo tar -C /usr/local -xzf "/tmp/${GO_TAR}"
    rm -f "/tmp/${GO_TAR}"

    log "Configure Go environment"
    local bashrc="$HOME/.bashrc"
    # Avoid duplicate entries on re-runs.
    if ! grep -q "GOROOT=/usr/local/go" "$bashrc"; then
        cat << EOF >> "$bashrc"

# Go ${GO_VERSION} environment
export GOROOT=/usr/local/go
export GOPATH=\$HOME/go
export PATH=\$PATH:\$GOROOT/bin:\$GOPATH/bin
export GOPROXY="https://proxy.golang.org,direct"
EOF
    fi

    mkdir -p "$HOME/go"
    activate_go_env
}

# ensure_go [skip] -- reuse an existing Go, otherwise install via the executed
# installer (same code path as `bash basic-env.sh`). skip=1 forbids installing.
ensure_go() {
    local skip="${1:-0}"
    if command -v go >/dev/null 2>&1; then
        ok "Go already available: $(go version)"
        return
    fi
    if [[ -x /usr/local/go/bin/go ]]; then
        export PATH="$PATH:/usr/local/go/bin"
        ok "Go found at /usr/local/go: $(go version)"
        return
    fi
    [[ $skip -eq 0 ]] || die "--skip-env given but Go not found in PATH" 2
    [[ "$(uname -s)" == "Linux" ]] || die "Go auto-install supports Linux only; install Go manually or use --skip-env" 2
    log "Installing Go via basic-env.sh"
    bash "$SKYFLOW_ROOT/basic-env.sh" || die "basic-env.sh failed" 2
    activate_go_env
    command -v go >/dev/null 2>&1 || die "Go still not found after basic-env.sh" 2
    ok "Go installed: $(go version)"
}

# ensure_envoy [skip] -- reuse Envoy at /root/envoy, otherwise install it via
# install-envoy.sh. Shared by role-control.sh and role-envoy.sh so co-located
# and standalone Envoy installs follow the same path.
ensure_envoy() {
    local skip="${1:-0}"
    if [[ $skip -eq 1 ]]; then
        log "Skipping Envoy install (--skip-envoy)"
        return
    fi
    if [[ -x /root/envoy ]]; then
        ok "Envoy already installed: /root/envoy"
        return
    fi
    [[ "$(uname -s)" == "Linux" ]] || die "Envoy auto-install supports Linux only; use --skip-envoy" 2
    log "Installing Envoy via install-envoy.sh"
    bash "$SKYFLOW_ROOT/install-envoy.sh" || die "install-envoy.sh failed" 2
    ok "Envoy installed: /root/envoy"
}

# apply_tuning [skip] -- run trans-optimization.sh on this machine. Every role
# script calls this so tuning is part of the shared per-machine base. Linux
# only; non-Linux hosts and skip=1 are skipped, and a failed tuning is a
# warning rather than a fatal error.
apply_tuning() {
    local skip="${1:-0}"
    if [[ $skip -eq 1 ]]; then
        log "Skipping kernel/network tuning (--skip-tuning)"
        return
    fi
    if [[ "$(uname -s)" != "Linux" ]]; then
        warn "Network tuning supports Linux only; skipping trans-optimization.sh"
        return
    fi
    log "Applying kernel/network tuning (trans-optimization.sh)"
    if [[ $EUID -eq 0 ]]; then
        bash "$SKYFLOW_ROOT/trans-optimization.sh" || warn "trans-optimization.sh failed; continuing"
    else
        sudo bash "$SKYFLOW_ROOT/trans-optimization.sh" || warn "trans-optimization.sh failed; continuing"
    fi
}

# set_control_host FILE URL TAG -- rewrite (or append) control_host in a
# module config.yaml; TAG names the module in the success message.
set_control_host() {
    local file="$1" url="$2" tag="$3"
    [[ -f "$file" ]] || die "config not found: $file" 1
    awk -v url="$url" '
        /^control_host:/ { print "control_host: \"" url "\""; done = 1; next }
        { print }
        END { if (!done) print "control_host: \"" url "\"" }
    ' "$file" > "$file.tmp" && mv "$file.tmp" "$file"
    ok "$tag control_host -> $url"
}

# --------------------------- executed installer ----------------------------
main_install() {
    disable_ufw_on_vultr
    install_basic_tools
    install_go
    log "All installation done!"
    ok "Go is ready! You can now run: go build ./... in each module directory"
}

# Run the installer only when executed directly; sourcing just defines helpers.
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    set -euo pipefail
    main_install
fi