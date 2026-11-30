"""Long-running per-VM process: counterpart of skyplane's GatewayDaemon + GatewayDaemonAPI.

The operator pipeline is assembled according to the VM's configured roles:
- src_gateway: read_object_store -> send (parallel ranged reads + round-robin
  dispatch to every relay)
- relay:       receive -> send (validate, then forward to dst_gateway)
- dst_gateway: receive -> write_object_store (disk reassembly + parallel part upload)

Start with: python -m skyplane_sim.daemon --config config.yaml --name vm1
"""

import argparse
import json
import logging
import socket
import socketserver
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from .chunk_store import ChunkStore
from .config import load_config
from .operators import RelaySender, TokenBucket, TransferError
from .protocol import OP_ACK, OP_CHUNK, ProtocolError, recv_frame, send_frame, sha256_hex
from .storage import MB, make_store

logger = logging.getLogger("skyplane_sim.daemon")


class Daemon:
    def __init__(self, config, self_name, chunk_dir=None):
        self.config = config
        self.vm = config.by_name(self_name)
        self.roles = set(self.vm.roles)
        self.relays = config.relays()
        self.dst_vm = config.dst_gateway()
        self.chunk_store = ChunkStore(chunk_dir or tempfile.mkdtemp(prefix="skyplane-sim-"))
        self._lock = threading.Lock()
        self.src_transfers = {}
        self.dst_transfers = {}
        # rate (MB/s) -> bucket shared by every transfer at that rate, so the cap
        # stays aggregate even when the client runs objects in parallel
        self._rate_buckets = {}
        self._forward_local = threading.local()

    def _rate_limiter(self, rate_MBps):
        """Return the shared limiter for this rate, or None when unlimited."""
        rate = float(rate_MBps or 0)
        if rate <= 0:
            return None
        with self._lock:
            bucket = self._rate_buckets.get(rate)
            if bucket is None:
                bucket = TokenBucket(rate * MB)
                self._rate_buckets[rate] = bucket
            return bucket

    # ---------- src_gateway: read_object_store -> send ----------

    def start_transfer(self, req):
        tid = req["transfer_id"]
        with self._lock:
            if tid in self.src_transfers:
                return
            self.src_transfers[tid] = {"state": "sending", "t0": time.time()}
        threading.Thread(target=self._run_src, args=(req,), daemon=True).start()

    def _run_src(self, req):
        tid = req["transfer_id"]
        entry = self.src_transfers[tid]
        try:
            store = make_store(req["src"])
            key = req["key"]
            size = store.size(key)
            chunk_size = max(1, int(float(req["chunk_size_mb"]) * MB))
            num_chunks = max(1, (size + chunk_size - 1) // chunk_size)
            sender = RelaySender(
                self.relays,
                num_connections=int(req["num_connections"]),
                rate_limiter=self._rate_limiter(req.get("max_rate_MBps")),
            )
            entry["total_bytes"] = size
            entry["num_chunks"] = num_chunks

            def task(idx):
                offset = idx * chunk_size
                length = min(chunk_size, size - offset)
                data = store.read_range(key, offset, length)
                meta = {
                    "transfer_id": tid,
                    "key": key,
                    "dst_key": req["dst_key"],
                    "idx": idx,
                    "num_chunks": num_chunks,
                    "offset": offset,
                    "size": length,
                    "sha256": sha256_hex(data),
                }
                sender.send_chunk(sender.relay_for(idx), meta, data)

            workers = int(req["num_connections"]) * len(self.relays)
            with ThreadPoolExecutor(max_workers=workers) as pool:
                list(pool.map(task, range(num_chunks)))
            entry["bytes_per_relay"] = dict(sender.bytes_per_relay)
            entry["state"] = "done"
        except Exception as exc:
            logger.exception("transfer %s failed on src", tid)
            entry["state"] = "error"
            entry["error"] = str(exc)
        finally:
            entry["t1"] = time.time()
            entry["elapsed_s"] = entry["t1"] - entry["t0"]

    # ---------- dst_gateway: receive -> write_object_store ----------

    def register_dst(self, req):
        tid = req["transfer_id"]
        with self._lock:
            self.dst_transfers.setdefault(
                tid,
                {
                    "state": "waiting",
                    "dst": req["dst"],
                    "dst_key": req["dst_key"],
                    "bytes_received": 0,
                    "received_chunks": 0,
                },
            )

    def _accept_chunk(self, meta, payload):
        tid = meta["transfer_id"]
        self.chunk_store.register(tid, meta["key"], meta["num_chunks"])
        self.chunk_store.save(tid, meta["key"], meta["idx"], payload)
        start_upload = False
        with self._lock:
            entry = self.dst_transfers.setdefault(
                tid,
                {
                    "state": "waiting",
                    "dst": meta.get("dst"),
                    "dst_key": meta["dst_key"],
                    "bytes_received": 0,
                    "received_chunks": 0,
                },
            )
            now = time.time()
            entry.setdefault("t_first", now)
            entry["t_last_chunk"] = now
            entry["key"] = meta["key"]
            entry["num_chunks"] = meta["num_chunks"]
            entry["bytes_received"] += len(payload)
            entry["received_chunks"] = self.chunk_store.received_count(tid)
            if entry["state"] in ("waiting", "receiving"):
                entry["state"] = "receiving"
                if self.chunk_store.is_complete(tid):
                    entry["state"] = "uploading"
                    start_upload = True
        if start_upload:
            threading.Thread(target=self._run_dst_upload, args=(tid,), daemon=True).start()

    def _run_dst_upload(self, tid):
        entry = self.dst_transfers[tid]
        try:
            store = make_store(entry["dst"])
            chunks = self.chunk_store.iter_chunks(tid, entry["key"])
            store.write(entry["dst_key"], chunks, entry["num_chunks"])
            entry["state"] = "done"
        except Exception as exc:
            logger.exception("transfer %s failed on dst", tid)
            entry["state"] = "error"
            entry["error"] = str(exc)
        finally:
            entry["t_done"] = time.time()
            if "t_first" in entry:
                entry["elapsed_s"] = entry["t_done"] - entry["t_first"]
                if entry["elapsed_s"] > 0:
                    entry["throughput_MBps"] = entry["bytes_received"] / entry["elapsed_s"] / 1e6
            self.chunk_store.cleanup(tid)

    # ---------- relay: receive -> forward ----------

    def _forward_conn(self):
        sock = getattr(self._forward_local, "sock", None)
        if sock is None:
            sock = socket.create_connection((self.dst_vm.host, self.dst_vm.port), timeout=300)
            sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
            self._forward_local.sock = sock
        return sock

    def _forward_chunk(self, meta, payload):
        try:
            sock = self._forward_conn()
            send_frame(sock, OP_CHUNK, meta, payload)
            op, ack_meta, _ = recv_frame(sock)
            if op != OP_ACK or ack_meta.get("status") != "ok":
                raise TransferError(f"dst rejected chunk: {ack_meta.get('error')}")
        except (ConnectionError, OSError, ProtocolError):
            sock = getattr(self._forward_local, "sock", None)
            if sock is not None:
                try:
                    sock.close()
                except OSError:
                    pass
            self._forward_local.sock = None
            raise

    def handle_chunk(self, meta, payload):
        """Dispatch an incoming CHUNK according to this VM's roles; returns ACK meta."""
        try:
            if sha256_hex(payload) != meta.get("sha256"):
                raise TransferError(f"sha256 mismatch on chunk {meta.get('idx')}")
            if "dst_gateway" in self.roles:
                self._accept_chunk(meta, payload)
            else:
                self._forward_chunk(meta, payload)
            return {"status": "ok", "transfer_id": meta["transfer_id"], "idx": meta["idx"]}
        except Exception as exc:
            logger.warning("chunk handling failed: %s", exc)
            return {
                "status": "error",
                "transfer_id": meta.get("transfer_id"),
                "idx": meta.get("idx"),
                "error": str(exc),
            }

    # ---------- server entry points ----------

    def make_tcp_server(self):
        daemon = self

        class Handler(socketserver.BaseRequestHandler):
            def setup(self):
                self.request.settimeout(600)

            def handle(self):
                while True:
                    try:
                        op, meta, payload = recv_frame(self.request)
                    except (ProtocolError, ConnectionError, OSError, socket.timeout):
                        return
                    if op != OP_CHUNK:
                        return
                    ack = daemon.handle_chunk(meta, payload)
                    try:
                        send_frame(self.request, OP_ACK, ack)
                    except (ConnectionError, OSError):
                        return

        socketserver.ThreadingTCPServer.allow_reuse_address = True
        return socketserver.ThreadingTCPServer(("0.0.0.0", self.vm.port), Handler)

    def make_http_server(self):
        daemon = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, fmt, *args):
                logger.debug("api: " + fmt, *args)

            def _json(self, code, body):
                data = json.dumps(body).encode("utf-8")
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def _body(self):
                length = int(self.headers.get("Content-Length", 0))
                return json.loads(self.rfile.read(length)) if length else {}

            def do_GET(self):
                if self.path == "/health":
                    self._json(200, {"ok": True, "name": daemon.vm.name, "roles": sorted(daemon.roles)})
                elif self.path.startswith("/transfers/"):
                    tid = self.path[len("/transfers/") :]
                    self._json(
                        200,
                        {"src": daemon.src_transfers.get(tid), "dst": daemon.dst_transfers.get(tid)},
                    )
                else:
                    self._json(404, {"error": "not found"})

            def do_POST(self):
                try:
                    req = self._body()
                    if self.path == "/transfers":
                        if "dst_gateway" in daemon.roles:
                            daemon.register_dst(req)
                        if "src_gateway" in daemon.roles:
                            daemon.start_transfer(req)
                        self._json(200, {"ok": True, "transfer_id": req.get("transfer_id")})
                    elif self.path == "/objects/list":
                        store = make_store(req["store"])
                        objects = store.list(req.get("prefix", ""))
                        self._json(200, {"objects": [{"key": k, "size": s} for k, s in objects]})
                    else:
                        self._json(404, {"error": "not found"})
                except Exception as exc:
                    logger.exception("api error")
                    self._json(500, {"error": str(exc)})

        return ThreadingHTTPServer(("0.0.0.0", self.vm.api_port), Handler)

    def run(self):
        tcp_server = self.make_tcp_server()
        http_server = self.make_http_server()
        threading.Thread(target=tcp_server.serve_forever, daemon=True).start()
        threading.Thread(target=http_server.serve_forever, daemon=True).start()
        logger.info(
            "daemon %s up: roles=%s tcp=:%d api=:%d relays=%d",
            self.vm.name, sorted(self.roles), self.vm.port, self.vm.api_port, len(self.relays),
        )
        try:
            while True:
                time.sleep(3600)
        except KeyboardInterrupt:
            pass
        finally:
            tcp_server.shutdown()
            http_server.shutdown()


def main(argv=None):
    parser = argparse.ArgumentParser(description="skyplane-sim gateway daemon")
    parser.add_argument("--config", required=True, help="path to the YAML config file")
    parser.add_argument("--name", required=True, help="this machine's vm name in the config")
    parser.add_argument("--chunk-dir", default=None, help="chunk spool directory (temp dir by default)")
    args = parser.parse_args(argv)
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(name)s %(levelname)s %(message)s")
    config = load_config(args.config)
    Daemon(config, args.name, args.chunk_dir).run()


if __name__ == "__main__":
    main()