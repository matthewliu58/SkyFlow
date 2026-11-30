#!/usr/bin/env bash
set -e

if sudo dmidecode -s system-manufacturer 2>/dev/null | grep -qi "vultr"; then
    echo "==> Vultr machine detected, disabling UFW firewall..."
    sudo ufw disable
    sudo systemctl stop ufw
    sudo systemctl disable ufw
else
    echo "==> Not Vultr machine, skip UFW disable"
fi

GO_VERSION="1.21.3"
GO_TAR="go${GO_VERSION}.linux-amd64.tar.gz"
GO_URL="https://dl.google.com/go/${GO_TAR}"

echo "==> Update system"
sudo apt update && sudo apt upgrade -y

echo "==> Install basic tools"
sudo apt install -y git vim wget build-essential ca-certificates libssl-dev pkg-config

# ---------- tier-1 essential tools ----------
echo "==> Install tier-1 essential tools (curl / htop / tmux)"
sudo apt install -y curl htop tmux
echo "==> Verify tier-1 tools installation"
curl --version | head -n 1
htop --version
tmux -V
# -------------------------------------------

echo "==> Install Go ${GO_VERSION}"
if [ -d "/usr/local/go" ]; then
    echo "Found existing /usr/local/go, backing up to /usr/local/go.bak"
    sudo mv /usr/local/go /usr/local/go.bak
fi

wget -q ${GO_URL} -O /tmp/${GO_TAR}
sudo tar -C /usr/local -xzf /tmp/${GO_TAR}
rm -f /tmp/${GO_TAR}

echo "==> Configure Go environment"
BASHRC="$HOME/.bashrc"

# 避免重复写入
if ! grep -q "GOROOT=/usr/local/go" "$BASHRC"; then
cat << EOF >> "$BASHRC"

# Go ${GO_VERSION} environment
export GOROOT=/usr/local/go
export GOPATH=\$HOME/go
export PATH=\$PATH:\$GOROOT/bin:\$GOPATH/bin
export GOPROXY="https://proxy.golang.org,direct"
EOF
fi

mkdir -p "$HOME/go"

# ==== Activate Go environment immediately (key! no need to source ~/.bashrc) ====
export GOROOT=/usr/local/go
export GOPATH=$HOME/go
export PATH=$PATH:$GOROOT/bin:$GOPATH/bin

# ===== Done =====
echo -e "\n==> All installation done!"
echo "Go is ready!"
echo "You can now run: go build ./... in each module directory"