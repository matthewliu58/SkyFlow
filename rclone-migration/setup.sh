#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# setup.sh -- one-shot environment bootstrap for the rclone-migration baseline.
#
# Installs the tools migrate.sh needs (rclone + python3), optionally creates
# the rclone remotes, and finally verifies that everything is ready to run.
#
# Usage:
#   ./setup.sh                 install rclone + python3, then verify
#   ./setup.sh --check         verify only, never touches the system
#   ./setup.sh --list          list the configured rclone remotes
#   ./setup.sh --config        open the interactive `rclone config` wizard
#   ./setup.sh --src s3:src-bucket/prefix --dst gcs:dst-bucket/prefix \
#              --src-type s3 --dst-type gcs
#                              create/update both remotes non-interactively
#                              (credentials are read from environment vars)
#
# Non-interactive credentials (only used together with --src-type/--dst-type):
#   type=s3     AWS_ACCESS_KEY_ID  AWS_SECRET_ACCESS_KEY  [AWS_DEFAULT_REGION]
#               [AWS_PROVIDER]     [AWS_ENDPOINT]        [AWS_ACL]
#   type=gcs    GOOGLE_APPLICATION_CREDENTIALS           [GCP_PROJECT]
#   type=azure  AZURE_STORAGE_ACCOUNT  AZURE_STORAGE_KEY
#
# Exit codes:
#   0 ok   1 bad argument
#   2 dependency missing (rclone / python3 / package manager)
#   3 remote missing, unconfigured or credentials not provided
#   4 unsupported OS
# ---------------------------------------------------------------------------
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

MODE="install"
SRC=""
DST=""
SRC_TYPE=""
DST_TYPE=""

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

usage() {
    # Print the header comment block (stops at the first non-comment line).
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "${BASH_SOURCE[0]}"
    exit 0
}

# ---- argument parsing -----------------------------------------------------
while [[ $# -gt 0 ]]; do
    case "$1" in
        --check)    MODE="check" ;;
        --config)   MODE="config" ;;
        --list)     MODE="list" ;;
        --src)      SRC="${2:-}"; shift ;;
        --dst)      DST="${2:-}"; shift ;;
        --src-type) SRC_TYPE="${2:-}"; shift ;;
        --dst-type) DST_TYPE="${2:-}"; shift ;;
        -h|--help)  usage ;;
        *)          die "unknown argument: $1" 1 ;;
    esac
    shift
done

# ---- helpers --------------------------------------------------------------
SUDO=""
if [[ "${EUID:-$(id -u)}" -ne 0 ]] && command -v sudo >/dev/null 2>&1; then
    SUDO="sudo"
fi

detect_os() {
    case "$(uname -s)" in
        Darwin) echo "macos" ;;
        Linux)
            if command -v apt-get >/dev/null 2>&1; then
                echo "debian"
            elif command -v dnf >/dev/null 2>&1; then
                echo "rhel"
            elif command -v yum >/dev/null 2>&1; then
                echo "rhel"
            else
                echo "unknown"
            fi
            ;;
        *) echo "unknown" ;;
    esac
}

has() { command -v "$1" >/dev/null 2>&1; }

remote_exists() {
    rclone listremotes 2>/dev/null | grep -qx "${1}:"
}

# ---- installation ---------------------------------------------------------
install_tools() {
    local os="$1"
    local need_rclone=0 need_python=0

    has rclone  || need_rclone=1
    has python3 || need_python=1

    if [[ $need_rclone -eq 0 && $need_python -eq 0 ]]; then
        ok "rclone $(rclone version | head -n1 | awk '{print $2}') and $(python3 --version) already installed"
        return 0
    fi

    case "$os" in
        macos)
            has brew || die "Homebrew not found. Install it first: https://brew.sh" 2
            local pkgs="rclone"
            [[ $need_python -eq 1 ]] && pkgs="$pkgs python"
            log "brew install $pkgs (this can take a few minutes)"
            brew install $pkgs
            ;;
        debian)
            log "apt-get install rclone python3"
            $SUDO apt-get update -qq
            $SUDO apt-get install -y rclone python3
            ;;
        rhel)
            log "dnf install rclone python3"
            $SUDO dnf install -y rclone python3
            ;;
        *)
            die "unsupported OS. Install manually: rclone (https://rclone.org/install/) and python3" 4
            ;;
    esac
}

# ---- remote configuration -------------------------------------------------
put_remote() {
    local name="$1" type="$2"
    shift 2
    if remote_exists "$name"; then
        log "remote '$name' exists -- updating its settings"
        rclone config update "$name" "$@" >/dev/null
    else
        log "creating remote '$name' (type: $type)"
        rclone config create "$name" "$type" "$@" >/dev/null
    fi
}

create_remote_for() {
    local endpoint="$1" type="$2"
    local name="${endpoint%%:*}"

    [[ -n "$name" && "$name" != "$endpoint" ]] \
        || die "'$endpoint' is not a remote (expected 'name:path'), nothing to configure" 3
    [[ -n "$type" ]] \
        || die "no type given for '$endpoint' -- add --src-type/--dst-type (s3 | gcs | azure)" 3

    case "$type" in
        s3)
            [[ -n "${AWS_ACCESS_KEY_ID:-}" && -n "${AWS_SECRET_ACCESS_KEY:-}" ]] \
                || die "for s3 set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY" 3
            local args=(
                provider="${AWS_PROVIDER:-AWS}"
                env_auth=false
                access_key_id="$AWS_ACCESS_KEY_ID"
                secret_access_key="$AWS_SECRET_ACCESS_KEY"
                region="${AWS_DEFAULT_REGION:-us-east-1}"
            )
            [[ -n "${AWS_ENDPOINT:-}" ]] && args+=(endpoint="$AWS_ENDPOINT")
            [[ -n "${AWS_ACL:-}" ]]      && args+=(acl="$AWS_ACL")
            put_remote "$name" s3 "${args[@]}"
            ;;
        gcs)
            [[ -n "${GOOGLE_APPLICATION_CREDENTIALS:-}" ]] \
                || die "for gcs set GOOGLE_APPLICATION_CREDENTIALS to a service-account JSON path" 3
            [[ -f "$GOOGLE_APPLICATION_CREDENTIALS" ]] \
                || die "service-account file not found: $GOOGLE_APPLICATION_CREDENTIALS" 3
            local args=(
                service_account_file="$GOOGLE_APPLICATION_CREDENTIALS"
                bucket_policy_only=true
            )
            [[ -n "${GCP_PROJECT:-}" ]] && args+=(project_number="$GCP_PROJECT")
            put_remote "$name" "google cloud storage" "${args[@]}"
            ;;
        azure)
            [[ -n "${AZURE_STORAGE_ACCOUNT:-}" && -n "${AZURE_STORAGE_KEY:-}" ]] \
                || die "for azure set AZURE_STORAGE_ACCOUNT and AZURE_STORAGE_KEY" 3
            put_remote "$name" azureblob \
                account="$AZURE_STORAGE_ACCOUNT" key="$AZURE_STORAGE_KEY"
            ;;
        *)
            die "unsupported --src-type/--dst-type '$type' (use s3 | gcs | azure)" 3
            ;;
    esac
    ok "remote '$name' ready"
}

configure_remotes() {
    if [[ -n "$SRC" ]]; then
        create_remote_for "$SRC" "$SRC_TYPE"
    fi
    if [[ -n "$DST" ]]; then
        create_remote_for "$DST" "$DST_TYPE"
    fi
    list_remotes
}

list_remotes() {
    local remotes
    remotes="$(rclone listremotes 2>/dev/null || true)"
    if [[ -z "$remotes" ]]; then
        warn "no rclone remote configured yet -- run './setup.sh --config' (interactive) or './setup.sh --src ... --dst ...'"
    else
        log "configured remotes:"
        printf '   %s\n' $remotes
    fi
}

# ---- verification ---------------------------------------------------------
verify() {
    log "verifying environment"
    has rclone  || die "rclone missing -- rerun ./setup.sh to install it" 2
    has python3 || die "python3 missing -- rerun ./setup.sh to install it" 2

    ok "rclone  $(rclone version | head -n1 | awk '{print $2}')"
    ok "python  $(python3 --version 2>&1 | awk '{print $2}')"
    ok "migrate.sh present: $([[ -f "$SCRIPT_DIR/migrate.sh" ]] && echo yes || echo no)"

    list_remotes
}

# ---- main -----------------------------------------------------------------
os="$(detect_os)"

case "$MODE" in
    check)
        verify
        ;;
    list)
        has rclone || die "rclone missing -- rerun ./setup.sh to install it" 2
        list_remotes
        ;;
    config)
        has rclone || die "rclone missing -- rerun ./setup.sh to install it" 2
        log "opening interactive rclone config wizard"
        rclone config
        ;;
    install)
        log "detected OS: $os"
        install_tools "$os"
        if [[ -n "$SRC" || -n "$DST" ]]; then
            configure_remotes
        fi
        verify
        cat <<EOF

Next steps
  1. no credentials needed (self-test):  ./migrate.sh --local-demo
  2. configure remotes interactively:    ./setup.sh --config
  3. configured remotes:                 ./setup.sh --list
  4. real migration:                     ./migrate.sh <src> <dst>
EOF
        ;;
esac
