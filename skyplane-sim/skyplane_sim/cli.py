"""Client CLI: counterpart of skyplane's client orchestration layer (no planner).

Usage:
    python -m skyplane_sim cp s3://src-bucket/prefix gs://dst-bucket/prefix --config config.yaml
    python -m skyplane_sim cp /local/src /local/dst --config config.yaml   # local demo/test

Flow: list source objects via the src_gateway HTTP API -> dispatch per-object
transfers (parallelizable) -> poll dst_gateway status until done -> emit a
JSON report with elapsed time and throughput.
"""

import argparse
import json
import sys
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import requests

from .config import load_config


def parse_endpoint(uri: str):
    """Parse an endpoint URI into (store_desc, prefix). Supports s3://, gs:// and local paths."""
    if uri.startswith("s3://"):
        bucket, _, key = uri[len("s3://") :].partition("/")
        return {"type": "s3", "bucket": bucket}, key
    if uri.startswith("gs://"):
        bucket, _, key = uri[len("gs://") :].partition("/")
        return {"type": "gcs", "bucket": bucket}, key
    path = Path(uri).expanduser().resolve()
    if path.is_file():
        return {"type": "local", "root": str(path.parent)}, path.name
    return {"type": "local", "root": str(path)}, ""


def _api(vm, path):
    return f"http://{vm.host}:{vm.api_port}{path}"


def _dst_key(src_prefix: str, key: str, dst_prefix: str) -> str:
    relative = key[len(src_prefix) :] if src_prefix and key.startswith(src_prefix) else key
    relative = relative.lstrip("/")
    if not dst_prefix:
        return relative
    if dst_prefix.endswith("/"):
        return dst_prefix + relative
    # A dst prefix without a trailing slash: for a single object it is the target
    # file name; for multiple objects it acts as a directory prefix
    return dst_prefix + "/" + relative if relative else dst_prefix


def transfer_one(src_vm, dst_vm, req, timeout_s, poll_interval=0.5):
    """Dispatch a single-object transfer and poll until done; returns a metrics dict."""
    tid = req["transfer_id"]
    # Register on dst first (when one VM holds both roles the same daemon handles
    # each request), then start the src side
    resp = requests.post(_api(dst_vm, "/transfers"), json=req, timeout=30)
    resp.raise_for_status()
    resp = requests.post(_api(src_vm, "/transfers"), json=req, timeout=30)
    resp.raise_for_status()
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        status = requests.get(_api(dst_vm, f"/transfers/{tid}"), timeout=30).json()
        dst = status.get("dst") or {}
        src = status.get("src") or {}
        if src_vm.name != dst_vm.name:
            # Each daemon only reports the transfers it owns, so the src side
            # must be polled on the src_gateway when it is a different VM.
            src = requests.get(_api(src_vm, f"/transfers/{tid}"), timeout=30).json().get("src") or {}
        if dst.get("state") == "done":
            # dst can report done before the src side flushes its per-relay byte
            # counters, which would leave bytes_per_relay null in the report;
            # wait for src to settle as well.
            if src.get("state") not in ("done", "error"):
                time.sleep(poll_interval)
                continue
            return {
                "key": req["key"],
                "dst_key": req["dst_key"],
                "bytes": dst.get("bytes_received", 0),
                "elapsed_s": dst.get("elapsed_s"),
                "throughput_MBps": dst.get("throughput_MBps"),
                "bytes_per_relay": src.get("bytes_per_relay"),
            }
        if dst.get("state") == "error":
            raise RuntimeError(f"transfer {tid} failed on dst: {dst.get('error')}")
        if src.get("state") == "error":
            raise RuntimeError(f"transfer {tid} failed on src: {src.get('error')}")
        time.sleep(poll_interval)
    raise TimeoutError(f"transfer {tid} timed out after {timeout_s}s")


def run(argv=None):
    parser = argparse.ArgumentParser(prog="skyplane_sim", description="Skyplane data-transfer simulation client")
    parser.add_argument("command", choices=["cp"], help="cp: copy objects (prefix batches supported)")
    parser.add_argument("src", help="source endpoint: s3://bucket/prefix | gs://bucket/prefix | local path")
    parser.add_argument("dst", help="destination endpoint, same formats as src")
    parser.add_argument("--config", required=True, help="path to the YAML config file")
    parser.add_argument("--chunk-size-mb", type=float, default=None)
    parser.add_argument("--num-connections", type=int, default=None)
    parser.add_argument(
        "--max-rate-mbps",
        type=float,
        default=None,
        help="aggregate send-rate cap in MB/s shared by all connections and objects "
        "(0 = unlimited, default from config; comparable to rclone --bwlimit)",
    )
    parser.add_argument("--parallel-objects", type=int, default=4, help="number of objects transferred in parallel")
    parser.add_argument("--timeout", type=float, default=3600, help="per-object transfer timeout in seconds")
    parser.add_argument("--report", default=None, help="path of the JSON report")
    args = parser.parse_args(argv)

    config = load_config(args.config)
    src_vm = config.src_gateway()
    dst_vm = config.dst_gateway()
    chunk_size_mb = args.chunk_size_mb if args.chunk_size_mb is not None else config.transfer.chunk_size_mb
    num_connections = (
        args.num_connections if args.num_connections is not None else config.transfer.num_connections
    )
    max_rate_MBps = (
        args.max_rate_mbps
        if args.max_rate_mbps is not None
        else config.transfer.max_rate_MBps
    )
    if max_rate_MBps < 0:
        parser.error("--max-rate-mbps must be >= 0 (0 = unlimited)")

    src_desc, src_prefix = parse_endpoint(args.src)
    dst_desc, dst_prefix = parse_endpoint(args.dst)

    resp = requests.post(
        _api(src_vm, "/objects/list"), json={"store": src_desc, "prefix": src_prefix}, timeout=60
    )
    resp.raise_for_status()
    objects = resp.json()["objects"]
    if not objects:
        print(f"no objects found under {args.src}", file=sys.stderr)
        return 1
    print(f"{len(objects)} objects, relays={[vm.name for vm in config.relays()]}", file=sys.stderr)
    if max_rate_MBps > 0:
        print(f"rate cap: {max_rate_MBps} MB/s (aggregate)", file=sys.stderr)

    t0 = time.time()

    def do_one(obj):
        req = {
            "transfer_id": uuid.uuid4().hex,
            "src": src_desc,
            "key": obj["key"],
            "dst": dst_desc,
            "dst_key": _dst_key(src_prefix, obj["key"], dst_prefix),
            "chunk_size_mb": chunk_size_mb,
            "num_connections": num_connections,
            "max_rate_MBps": max_rate_MBps or None,
        }
        return transfer_one(src_vm, dst_vm, req, args.timeout)

    with ThreadPoolExecutor(max_workers=args.parallel_objects) as pool:
        results = list(pool.map(do_one, objects))
    elapsed = time.time() - t0
    total_bytes = sum(r["bytes"] for r in results)
    report = {
        "tool": "skyplane-sim",
        "src": args.src,
        "dst": args.dst,
        "num_relays": len(config.relays()),
        "chunk_size_mb": chunk_size_mb,
        "num_connections": num_connections,
        "max_rate_MBps": max_rate_MBps or None,
        "total_bytes": total_bytes,
        "elapsed_s": elapsed,
        "throughput_MBps": total_bytes / elapsed / 1e6 if elapsed > 0 else None,
        "objects": results,
    }
    if args.report:
        Path(args.report).write_text(json.dumps(report, indent=2))
    print(
        f"done: {total_bytes / 1e6:.2f} MB in {elapsed:.2f}s "
        f"({report['throughput_MBps']:.2f} MB/s)",
        file=sys.stderr,
    )
    return 0


def main():
    sys.exit(run())


if __name__ == "__main__":
    main()