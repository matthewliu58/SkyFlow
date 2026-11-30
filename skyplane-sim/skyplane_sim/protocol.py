"""TCP wire protocol.

Simplified from the skyplane gateway wire header: fixed-length binary header +
JSON metadata + binary payload.
Frame layout:
    magic(4B "SKPS") | op(1B) | meta_len(4B) | payload_len(4B) | meta(JSON) | payload
op: CHUNK=1 carries one data chunk; ACK=2 acknowledges success/failure.
"""

import hashlib
import json
import struct

MAGIC = b"SKPS"
OP_CHUNK = 1
OP_ACK = 2

_HEADER = struct.Struct("!4sBII")
HEADER_SIZE = _HEADER.size


class ProtocolError(Exception):
    """Raised on malformed frames or a truncated stream."""


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def encode_frame(op: int, meta: dict, payload: bytes = b"") -> bytes:
    meta_bytes = json.dumps(meta, separators=(",", ":")).encode("utf-8")
    return _HEADER.pack(MAGIC, op, len(meta_bytes), len(payload)) + meta_bytes + payload


def _read_exact(stream, n: int) -> bytes:
    """Read exactly n bytes from a socket (recv) or a file-like object (read)."""
    buf = bytearray()
    read = stream.recv if hasattr(stream, "recv") else stream.read
    while len(buf) < n:
        piece = read(n - len(buf))
        if not piece:
            raise ProtocolError(f"connection closed after {len(buf)}/{n} bytes")
        buf.extend(piece)
    return bytes(buf)


def recv_frame(stream):
    """Read one frame and return (op, meta, payload)."""
    magic, op, meta_len, payload_len = _HEADER.unpack(_read_exact(stream, HEADER_SIZE))
    if magic != MAGIC:
        raise ProtocolError(f"bad magic: {magic!r}")
    if op not in (OP_CHUNK, OP_ACK):
        raise ProtocolError(f"bad op: {op}")
    meta = json.loads(_read_exact(stream, meta_len).decode("utf-8"))
    payload = _read_exact(stream, payload_len) if payload_len else b""
    return op, meta, payload


def send_frame(sock, op: int, meta: dict, payload: bytes = b"") -> None:
    sock.sendall(encode_frame(op, meta, payload))