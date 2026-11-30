"""Config file loading and validation.

The number of relay VMs is entirely config-driven (>= 1 VM). Roles:
- src_gateway: reads the source object store and dispatches chunks (exactly 1)
- dst_gateway: reassembles received chunks and writes the destination store,
  also acts as a relay (exactly 1)
- relay:       pure forwarding middleman
A single VM may hold multiple roles; with only 1 VM it takes all three
(loopback forwarding).
"""

from dataclasses import dataclass, field
from pathlib import Path

import yaml

VALID_ROLES = {"src_gateway", "dst_gateway", "relay"}


@dataclass
class VMConfig:
    name: str
    host: str
    port: int = 9000
    api_port: int = 8080
    region: str = ""
    roles: list = field(default_factory=lambda: ["relay"])


@dataclass
class TransferDefaults:
    chunk_size_mb: float = 8.0
    num_connections: int = 16
    # Aggregate send-rate cap in MB/s (10^6) shared by all connections and all
    # objects; 0 disables throttling. Stands in for Skyplane's bandwidth tiering.
    max_rate_MBps: float = 0.0


@dataclass
class Config:
    vms: list
    transfer: TransferDefaults = field(default_factory=TransferDefaults)

    def by_name(self, name: str) -> VMConfig:
        for vm in self.vms:
            if vm.name == name:
                return vm
        raise KeyError(f"vm {name!r} not found in config")

    def with_role(self, role: str):
        return [vm for vm in self.vms if role in vm.roles]

    def src_gateway(self) -> VMConfig:
        return self.with_role("src_gateway")[0]

    def dst_gateway(self) -> VMConfig:
        return self.with_role("dst_gateway")[0]

    def relays(self):
        return self.with_role("relay")


def load_config(path) -> Config:
    raw = yaml.safe_load(Path(path).read_text())
    vms = []
    for item in raw.get("vms", []):
        roles = item.get("role", item.get("roles", ["relay"]))
        if isinstance(roles, str):
            roles = [roles]
        unknown = set(roles) - VALID_ROLES
        if unknown:
            raise ValueError(f"vm {item.get('name')}: unknown roles {unknown}")
        vms.append(
            VMConfig(
                name=item["name"],
                host=item["host"],
                port=int(item.get("port", 9000)),
                api_port=int(item.get("api_port", 8080)),
                region=item.get("region", ""),
                roles=roles,
            )
        )
    transfer_raw = raw.get("transfer", {}) or {}
    config = Config(
        vms=vms,
        transfer=TransferDefaults(
            chunk_size_mb=float(transfer_raw.get("chunk_size_mb", 8.0)),
            num_connections=int(transfer_raw.get("num_connections", 16)),
            max_rate_MBps=float(transfer_raw.get("max_rate_MBps", 0.0)),
        ),
    )
    _validate(config)
    return config


def _validate(config: Config) -> None:
    if not config.vms:
        raise ValueError("config must define at least 1 vm")
    names = [vm.name for vm in config.vms]
    if len(names) != len(set(names)):
        raise ValueError("duplicate vm names in config")
    for role in ("src_gateway", "dst_gateway"):
        count = len(config.with_role(role))
        if count != 1:
            raise ValueError(f"config must define exactly 1 {role}, got {count}")
    if not config.relays():
        raise ValueError("config must define at least 1 relay")
    if config.transfer.chunk_size_mb <= 0:
        raise ValueError("chunk_size_mb must be positive")
    if config.transfer.num_connections < 1:
        raise ValueError("num_connections must be >= 1")
    if config.transfer.max_rate_MBps < 0:
        raise ValueError("max_rate_MBps must be >= 0 (0 = unlimited)")