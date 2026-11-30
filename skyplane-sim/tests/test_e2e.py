"""End-to-end integration tests: LocalStore + local daemon subprocesses, no cloud
dependencies.

Parameterized over two topologies:
- 1 VM holding src_gateway/dst_gateway/relay at once (loopback)
- 3 VMs (src + dst + pure relay), chunks round-robined across all relays
Checks byte-exact destination files under multi-object, multi-chunk,
out-of-order arrival, and that the report carries throughput metrics.
"""

import json
import os
import socket
import subprocess
import sys
import time
from pathlib import Path

import pytest
import requests
import yaml

PROJECT_ROOT = Path(__file__).resolve().parents[1]


def _free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def _wait_health(api_port, timeout=15):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            resp = requests.get(f"http://127.0.0.1:{api_port}/health", timeout=1)
            if resp.status_code == 200:
                return
        except requests.RequestException:
            pass
        time.sleep(0.1)
    raise RuntimeError(f"daemon on api_port {api_port} did not become healthy")


@pytest.fixture(params=[1, 3], ids=["single-vm", "three-vms"])
def cluster(request, tmp_path):
    n_vms = request.param
    vms = []
    for i in range(n_vms):
        roles = ["relay"]
        if i == 0:
            roles.append("src_gateway")
        if i == n_vms - 1:
            roles.append("dst_gateway")
        vms.append(
            {
                "name": f"vm{i + 1}",
                "host": "127.0.0.1",
                "port": _free_port(),
                "api_port": _free_port(),
                "region": "local:test",
                "role": roles,
            }
        )
    config = {"vms": vms, "transfer": {"chunk_size_mb": 0.25, "num_connections": 4}}
    config_path = tmp_path / "config.yaml"
    config_path.write_text(yaml.safe_dump(config))

    procs = []
    log_files = []
    try:
        for vm in vms:
            log = open(tmp_path / f"{vm['name']}.log", "w")
            log_files.append(log)
            proc = subprocess.Popen(
                [
                    sys.executable, "-m", "skyplane_sim.daemon",
                    "--config", str(config_path),
                    "--name", vm["name"],
                    "--chunk-dir", str(tmp_path / f"chunks-{vm['name']}"),
                ],
                cwd=PROJECT_ROOT,
                stdout=log,
                stderr=subprocess.STDOUT,
                env={**os.environ, "PYTHONPATH": str(PROJECT_ROOT)},
            )
            procs.append(proc)
        for vm in vms:
            _wait_health(vm["api_port"])
        yield {"config_path": config_path, "vms": vms, "tmp_path": tmp_path}
    finally:
        for proc in procs:
            proc.terminate()
        for proc in procs:
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
        for log in log_files:
            log.close()


def test_cp_local_end_to_end(cluster):
    tmp_path = cluster["tmp_path"]
    src = tmp_path / "src"
    dst = tmp_path / "dst"
    src.mkdir()
    # multi-chunk object (1.3MB / 256KB = 6 chunks) + single-chunk small object
    # + empty object + nested-directory object
    payloads = {
        "big.bin": os.urandom(1_300_000),
        "small.bin": os.urandom(300 * 1024),
        "empty.bin": b"",
        "sub/nested.bin": os.urandom(700_000),
    }
    for key, data in payloads.items():
        path = src / key
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)

    report_path = tmp_path / "report.json"
    result = subprocess.run(
        [
            sys.executable, "-m", "skyplane_sim", "cp", str(src), str(dst),
            "--config", str(cluster["config_path"]),
            "--report", str(report_path),
            "--timeout", "120",
        ],
        cwd=PROJECT_ROOT,
        capture_output=True,
        text=True,
        timeout=180,
        env={**os.environ, "PYTHONPATH": str(PROJECT_ROOT)},
    )
    assert result.returncode == 0, f"cli failed:\n{result.stderr}"

    for key, data in payloads.items():
        assert (dst / key).read_bytes() == data, f"byte mismatch for {key}"

    report = json.loads(report_path.read_text())
    assert report["tool"] == "skyplane-sim"
    assert report["total_bytes"] == sum(len(d) for d in payloads.values())
    assert report["throughput_MBps"] > 0
    assert report["num_relays"] == len(cluster["vms"])
    # with multiple relays, chunks must be spread over every relay (big.bin has 6 chunks)
    big = next(o for o in report["objects"] if o["key"] == "big.bin")
    per_relay = big["bytes_per_relay"]
    assert sum(per_relay.values()) == len(payloads["big.bin"])
    if len(cluster["vms"]) > 1:
        assert all(v > 0 for v in per_relay.values())