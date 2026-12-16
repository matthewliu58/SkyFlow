#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# deploy-network.sh -- one-command network bootstrap from a machine inventory.
#
# Reads machines.conf (host, ssh user, password or "-", comma-separated roles),
# syncs this repository to every machine, and runs the role scripts there:
#
#   control  -> role-control.sh --server-ip <host>   (control-plane + Envoy)
#   envoy    -> role-envoy.sh                        (standalone Envoy)
#   data     -> role-data.sh --control-host http://<control-host>:8081
#   client   -> role-client.sh --control-host http://<control-host>:8081
#
# Machines are processed in dependency order (control -> envoy -> data ->
# client), regardless of their order in the config file. When a machine has
# both control and envoy roles, envoy is skipped as a separate step because
# role-control.sh already installs and control-plane starts/manages Envoy.
#
# Every remote role script runs the shared per-machine base first (Go/tools via
# basic-env.sh, kernel/network tuning via trans-optimization.sh).
#
# Usage:
#   ./deploy-network.sh                    use ./machines.conf
#   ./deploy-network.sh --config FILE      alternate inventory file
#   ./deploy-network.sh --dry-run          print actions without connecting
#   ./deploy-network.sh --no-sync          skip code sync (re-run roles only)
#   ./deploy-network.sh --only HOST        only touch selected host(s);
#                                          HOST can be a comma-separated list and
#                                          --only may be repeated
#   ./deploy-network.sh --help             show this help
#
# Auth:
#   - Password column "-" means SSH key auth (no password supplied).
#   - Any password requires `sshpass` on THIS machine (brew/apt install
#     sshpass); key auth has no extra dependency.
#
# Exit codes:
#   0 ok   1 bad config/argument   2 environment/sync failed   3 remote role failed
# ---------------------------------------------------------------------------
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ok]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*" >&2; }
die()  { local code="${2:-1}"; printf '\033[1;31m[fail]\033[0m %s\n' "$1" >&2; exit "$code"; }

usage() {
    awk 'NR > 1 { if (/^#/) { sub(/^# ?/, ""); print } else { exit } }' "${BASH_SOURCE[0]}"
}

CONFIG="$ROOT/machines.conf"
DRY_RUN=0
NO_SYNC=0
ONLY_HOSTS=()
while [[ $# -gt 0 ]]; do
    case "$1" in
        --config)  CONFIG="${2:-}"; shift
                   [[ -n "$CONFIG" ]] || die "--config needs a file" 1 ;;
        --dry-run) DRY_RUN=1 ;;
        --no-sync) NO_SYNC=1 ;;
        --only)
                   _only_val="${2:-}"; shift
                   [[ -n "$_only_val" ]] || die "--only needs a host" 1
                   IFS=',' read -r -a _only_parts <<< "$_only_val"
                   for _p in "${_only_parts[@]}"; do
                       [[ -n "$_p" ]] || die "--only got an empty host" 1
                       ONLY_HOSTS+=("$_p")
                   done ;;
        --help|-h) usage; exit 0 ;;
        *)         die "unknown argument: $1 (see --help)" 1 ;;
    esac
    shift
done

[[ -f "$CONFIG" ]] || die "inventory not found: $CONFIG (create machines.conf with 'host user password|- roles', see README)" 1

# ------------------------------- inventory ---------------------------------
declare -a HOSTS=() USERS=() PASSES=() ROLES=() EXTRAS=()

valid_role() {
    case "$1" in
        control|envoy|data|client) return 0 ;;
        *) return 1 ;;
    esac
}

parse_config() {
    local lineno=0 line host user pass roles extra role
    while IFS= read -r line || [[ -n "$line" ]]; do
        lineno=$((lineno + 1))
        line="${line%%#*}"
        [[ -n "${line//[[:space:]]/}" ]] || continue
        read -r host user pass roles extra <<< "$line"
        if [[ -z "${host:-}" || -z "${user:-}" || -z "${pass:-}" || -z "${roles:-}" ]]; then
            die "$CONFIG:$lineno: expected 'host user password|- roles [extra flags]'" 1
        fi
        if [[ "$pass" == "none" ]]; then
            pass="-"
        fi
        IFS=',' read -r -a role_list <<< "$roles"
        for role in "${role_list[@]}"; do
            valid_role "$role" || die "$CONFIG:$lineno: unknown role '$role' (allowed: control,envoy,data,client)" 1
        done
        HOSTS+=("$host")
        USERS+=("$user")
        PASSES+=("$pass")
        ROLES+=("$roles")
        EXTRAS+=("${extra:-}")
    done < "$CONFIG"
    [[ ${#HOSTS[@]} -gt 0 ]] || die "$CONFIG: no machines defined" 1
}

parse_config

has_role() {
    local i="$1" role="$2"
    [[ ",${ROLES[$i]}," == *",$role,"* ]]
}

CONTROL_HOST=""
for i in "${!HOSTS[@]}"; do
    if has_role "$i" control; then
        CONTROL_HOST="${HOSTS[$i]}"
        break
    fi
done

NEEDS_CONTROL=0
for i in "${!HOSTS[@]}"; do
    if has_role "$i" data || has_role "$i" client; then
        NEEDS_CONTROL=1
        break
    fi
done
if [[ $NEEDS_CONTROL -eq 1 && -z "$CONTROL_HOST" ]]; then
    die "$CONFIG: data/client machines need a machine with the 'control' role" 1
fi
CONTROL_URL="http://${CONTROL_HOST}:8081"

# ------------------------------- transport ---------------------------------
if [[ $DRY_RUN -eq 0 ]]; then
    for i in "${!HOSTS[@]}"; do
        if [[ "${PASSES[$i]}" != "-" ]] && ! command -v sshpass >/dev/null 2>&1; then
            die "machine ${HOSTS[$i]} uses password auth but sshpass is not installed locally (install sshpass or switch to SSH key with '-')" 2
        fi
    done
fi

ssh_exec() {
    local i="$1" cmd="$2"
    local target="${USERS[$i]}@${HOSTS[$i]}"
    local pass="${PASSES[$i]}"
    if [[ "$pass" == "-" ]]; then
        ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=15 "$target" "$cmd"
    else
        SSHPASS="$pass" sshpass -e ssh -o StrictHostKeyChecking=accept-new -o ConnectTimeout=15 "$target" "$cmd"
    fi
}

TAR_EXCLUDES=(
    --exclude='./.git'
    --exclude='./.idea'
    --exclude='./.vscode'
    --exclude='.DS_Store'
    --exclude='./experiment'
    --exclude='./skyplane-sim'
    --exclude='./rclone-migration'
    --exclude='./machines.conf'
    --exclude='*/__pycache__'
    --exclude='*.pyc'
    --exclude='*/.venv'
    --exclude='./wheels'
    --exclude='./client-plugin/client-plugin'
    --exclude='./control-plane/control-plane'
    --exclude='./data-plane/data-plane'
    --exclude='./data-proxy/data-proxy'
    --exclude='./client-plugin/log'
    --exclude='./control-plane/log'
    --exclude='./data-plane/log'
    --exclude='./data-proxy/log'
    --exclude='./client-plugin/nohup.out'
    --exclude='./control-plane/nohup.out'
    --exclude='./data-plane/nohup.out'
    --exclude='./data-proxy/nohup.out'
    --exclude='./control-plane/vm_storage'
    --exclude='./control-plane/.etcd-run-test'
)

sync_repo() {
    local i="$1"
    if [[ $NO_SYNC -eq 1 ]]; then
        log "[$i] ${HOSTS[$i]}: code sync skipped (--no-sync)"
        return 0
    fi
    if [[ $DRY_RUN -eq 1 ]]; then
        log "[$i] ${HOSTS[$i]}: would sync repo to \$HOME/SkyFlow"
        return 0
    fi
    log "Syncing repository to ${USERS[$i]}@${HOSTS[$i]}:\$HOME/SkyFlow"
    local remote_cmd='mkdir -p "$HOME/SkyFlow" && tar -xzf - -C "$HOME/SkyFlow"'
    if ! tar -C "$ROOT" -czf - "${TAR_EXCLUDES[@]}" . | ssh_exec "$i" "$remote_cmd"; then
        die "repository sync failed on ${HOSTS[$i]}" 2
    fi
}

# --------------------------- role command mapping --------------------------
build_role_cmd() {
    local i="$1" role="$2"
    local cmd=""
    case "$role" in
        control) cmd="bash role-control.sh --server-ip ${HOSTS[$i]}" ;;
        envoy)   cmd="bash role-envoy.sh" ;;
        data)    cmd="bash role-data.sh --control-host ${CONTROL_URL}" ;;
        client)  cmd="bash role-client.sh --control-host ${CONTROL_URL}" ;;
    esac
    if [[ -n "${EXTRAS[$i]}" ]]; then
        cmd="$cmd ${EXTRAS[$i]}"
    fi
    printf '%s' "$cmd"
}

run_remote_role() {
    local i="$1" cmd="$2"
    if [[ $DRY_RUN -eq 1 ]]; then
        log "[$i] ${USERS[$i]}@${HOSTS[$i]}: $cmd"
        return 0
    fi
    log "Running on ${USERS[$i]}@${HOSTS[$i]}: $cmd"
    if ! ssh_exec "$i" "cd \"\$HOME/SkyFlow\" && $cmd"; then
        die "remote role failed on ${HOSTS[$i]}: $cmd" 3
    fi
}

matches_only() {
    local i="$1" p
    [[ ${#ONLY_HOSTS[@]} -eq 0 ]] && return 0
    for p in "${ONLY_HOSTS[@]}"; do
        if [[ "${HOSTS[$i]}" == "$p" || "${USERS[$i]}@${HOSTS[$i]}" == "$p" ]]; then
            return 0
        fi
    done
    return 1
}

# ------------------------------ orchestration ------------------------------
# Indexed flags (bash 3.2 compatible, unlike associative arrays).
PROCESSED=()
for i in "${!HOSTS[@]}"; do
    PROCESSED[$i]=0
done
for phase in control envoy data client; do
    for i in "${!HOSTS[@]}"; do
        [[ "${PROCESSED[$i]}" -eq 0 ]] || continue
        has_role "$i" "$phase" || continue
        matches_only "$i" || continue
        PROCESSED[$i]=1
        sync_repo "$i"
        for role in control envoy data client; do
            has_role "$i" "$role" || continue
            if [[ "$role" == "envoy" ]] && has_role "$i" control; then
                log "[$i] ${HOSTS[$i]}: Envoy is co-located with control-plane; role-control.sh handles install/start"
                continue
            fi
            run_remote_role "$i" "$(build_role_cmd "$i" "$role")"
        done
    done
done

if [[ $DRY_RUN -eq 1 ]]; then
    ok "Dry run complete (no changes made)"
else
    ok "Network bootstrap finished (control API: ${CONTROL_URL})"
fi
