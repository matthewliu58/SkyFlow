"""Transfer operators: simplified port of skyplane/gateway/operators/.

- RelaySender corresponds to GatewaySender: it keeps num_connections parallel TCP
  connections per relay, round-robins chunks across relays and waits for an ACK
  after each send.
- Receive / forward / write-back logic is assembled per role in daemon.py
  (counterparts of GatewayReceiver / GatewayObjStoreReadOperator /
  GatewayObjStoreWriteOperator in the pipeline).
"""

import socket
import threading

from .protocol import OP_ACK, OP_CHUNK, ProtocolError, recv_frame, send_frame


class TransferError(Exception):
    """Chunk transfer failure (checksum mismatch / peer error / broken connection)."""


class RelaySender:
    def __init__(self, relays, num_connections=16, timeout=300):
        self.relays = list(relays)
        if not self.relays:
            raise ValueError("at least one relay is required")
        self.num_connections = num_connections
        self.timeout = timeout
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