"""Config loading/validation tests: variable VM count (>= 1), shared roles,
invalid configs rejected."""

import pytest

from skyplane_sim.config import load_config


def _write(tmp_path, text):
    path = tmp_path / "config.yaml"
    path.write_text(text)
    return path


def test_single_vm_all_roles(tmp_path):
    path = _write(
        tmp_path,
        """
vms:
  - {name: solo, host: 127.0.0.1, role: [src_gateway, dst_gateway, relay]}
transfer: {chunk_size_mb: 1, num_connections: 2}
""",
    )
    cfg = load_config(path)
    assert len(cfg.vms) == 1
    assert cfg.src_gateway().name == "solo"
    assert cfg.dst_gateway().name == "solo"
    assert [vm.name for vm in cfg.relays()] == ["solo"]
    assert cfg.transfer.chunk_size_mb == 1


def test_multi_vm_dynamic_relays(tmp_path):
    path = _write(
        tmp_path,
        """
vms:
  - {name: a, host: 127.0.0.1, role: [src_gateway, relay]}
  - {name: b, host: 127.0.0.1, role: [dst_gateway, relay]}
  - {name: c, host: 127.0.0.1, role: relay}
  - {name: d, host: 127.0.0.1, role: relay}
  - {name: e, host: 127.0.0.1, role: relay}
""",
    )
    cfg = load_config(path)
    assert len(cfg.relays()) == 5  # relay count is never hardcoded
    assert cfg.src_gateway().name == "a"
    assert cfg.dst_gateway().name == "b"
    assert cfg.transfer.chunk_size_mb == 8.0  # defaults


def test_string_role_normalized(tmp_path):
    path = _write(
        tmp_path,
        "vms:\n  - {name: solo, host: 127.0.0.1, role: relay}\n",
    )
    with pytest.raises(ValueError):  # missing src/dst gateway
        load_config(path)


def test_reject_empty(tmp_path):
    path = _write(tmp_path, "vms: []\n")
    with pytest.raises(ValueError):
        load_config(path)


def test_reject_duplicate_gateway(tmp_path):
    path = _write(
        tmp_path,
        """
vms:
  - {name: a, host: 127.0.0.1, role: [src_gateway, relay]}
  - {name: b, host: 127.0.0.1, role: [src_gateway, dst_gateway, relay]}
""",
    )
    with pytest.raises(ValueError):
        load_config(path)


def test_reject_unknown_role(tmp_path):
    path = _write(
        tmp_path,
        "vms:\n  - {name: a, host: 127.0.0.1, role: planner}\n",
    )
    with pytest.raises(ValueError):
        load_config(path)


def test_rate_cap_defaults_to_unlimited(tmp_path):
    path = _write(
        tmp_path,
        "vms:\n  - {name: solo, host: 127.0.0.1, role: [src_gateway, dst_gateway, relay]}\n",
    )
    assert load_config(path).transfer.max_rate_MBps == 0.0


def test_rate_cap_from_config(tmp_path):
    path = _write(
        tmp_path,
        "vms:\n  - {name: solo, host: 127.0.0.1, role: [src_gateway, dst_gateway, relay]}\n"
        "transfer: {max_rate_MBps: 25}\n",
    )
    assert load_config(path).transfer.max_rate_MBps == 25.0


def test_reject_negative_rate_cap(tmp_path):
    path = _write(
        tmp_path,
        "vms:\n  - {name: solo, host: 127.0.0.1, role: [src_gateway, dst_gateway, relay]}\n"
        "transfer: {max_rate_MBps: -1}\n",
    )
    with pytest.raises(ValueError):
        load_config(path)