"""Transfer operators: simplified port of skyplane/gateway/operators/.

- RelaySender corresponds to GatewaySender: it keeps num_connections parallel TCP
  connections per relay, round-robins chunks across relays and waits for an ACK
  after each send.
- TokenBucket is the optional aggregate send-rate cap (the stand-in for
  Skyplane's bandwidth tiering): throttling happens at the source before a
  chunk goes on the wire, never by dropping at a relay.
- Receive / forward / write-back logic is assembled per role in daemon.py
  (counterparts of GatewayReceiver / GatewayObjStoreReadOperator /
  GatewayObjStoreWriteOperator in the pipeline).
"""

import socket
import threading
import time

from .protocol import OP_ACK, OP_CHUNK, ProtocolError, recv_frame, send_frame


class TransferError(Exception):
    """Chunk transfer failure (checksum mismatch / peer error / broken connection)."""


class TokenBucket:
    """Aggregate (cross-connection) send-rate limiter.

    Mirrors rclone's --bwlimit semantics so the two baselines stay comparable:
    one bucket refilled at `rate` bytes/s with a one-second burst allowance,
    shared by every connection and every object, so N parallel streams still
    add up to the configured rate instead of N times it.

    Throttling is proactive: callers sleep before sending rather than having a
    downstream hop reject or drop the chunk.
    """

    def __init__(self, rate_bytes_per_s, burst_bytes=None):
        rate = float(rate_bytes_per_s)
        if rate <= 0:
            raise ValueError("rate must be positive")
        self.rate = rate
        self.capacity = float(burst_bytes if burst_bytes is not None else rate)
        if self.capacity <= 0:
            raise ValueError("burst must be positive")
        self._tokens = self.capacity
        self._updated = time.monotonic()
        self._lock = threading.Lock()

    def acquire(self, n: int) -> None:
        """Block until `n` bytes may be sent at the configured rate."""
        if n <= 0:
            return
        while True:
            with self._lock:
                now = time.monotonic()
                self._tokens = min(
                    self.capacity, self._tokens + (now - self._updated) * self.rate
                )
                self._updated = now
                if n > self.capacity:
                    # A chunk larger than the whole bucket can never be paid for
                    # out of the current capacity, so widen it instead of stalling.
                    self.capacity = float(n)
                if self._tokens >= n:
                    self._tokens -= n
                    return
                wait = (n - self._tokens) / self.rate
            # Sleep outside the lock so other workers keep refilling the bucket.
            time.sleep(min(max(wait, 0.001), 0.5))


class RelaySender:
    def __init__(self, relays, num_connections=16, timeout=300, rate_limiter=None):
        self.relays = list(relays)
        if not self.relays:
            raise ValueError("at least one relay is required")
        self.num_connections = num_connections
        self.timeout = timeout
        self.rate_limiter = rate_limiter
        self._local = threading.local()
        self._stats_lock = threading.Lock()
        self.bytes_per_relay = {vm.name: 0 for vm in self.relays}

    def _conn(self, vm):
        """Per-thread persistent connections: each worker thread reuses one TCP
        connection per relay."""
        conns = getattr(self._local, "conns", None)
        if conns is None:
            conns = {}
            self._local.conns = conns
        sock = conns.get(vm.name)
        if sock is None:
            sock = socket.create_connection((vm.host, vm.port), timeout=self.timeout)
            sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
            conns[vm.name] = sock
        return sock

    def _drop(self, vm):
        conns = getattr(self._local, "conns", {})
        sock = conns.pop(vm.name, None)
        if sock is not None:
            try:
                sock.close()
            except OSError:
                pass

    def relay_for(self, idx: int):
        return self.relays[idx % len(self.relays)]

    def send_chunk(self, vm, meta: dict, payload: bytes) -> None:
        """Send one chunk and wait for its ACK; reconnect and resend once on a
        broken connection."""
        # Charge the limiter once per logical chunk: a retransmit reuses the
        # already-paid allowance instead of halving the effective rate.
        if self.rate_limiter is not None:
            self.rate_limiter.acquire(len(payload))
        for attempt in (0, 1):
            try:
                sock = self._conn(vm)
                send_frame(sock, OP_CHUNK, meta, payload)
                op, ack_meta, _ = recv_frame(sock)
                if op != OP_ACK:
                    raise TransferError(f"expected ACK, got op={op}")
                if ack_meta.get("status") != "ok":
                    raise TransferError(f"relay {vm.name} rejected chunk: {ack_meta.get('error')}")
                with self._stats_lock:
                    self.bytes_per_relay[vm.name] += len(payload)
                return
            except (ConnectionError, OSError, ProtocolError):
                self._drop(vm)
                if attempt == 1:
                    raise TransferError(f"relay {vm.name} unreachable after retry")

    def close(self):
        conns = getattr(self._local, "conns", {})
        for sock in conns.values():
            try:
                sock.close()
            except OSError:
                pass
        conns.clear()