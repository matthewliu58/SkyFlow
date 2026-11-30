"""Protocol unit tests: frame round-trips, bad magic, truncated streams."""

import io
import socket
import threading

import pytest

from skyplane_sim.protocol import (
    OP_ACK,
    OP_CHUNK,
    ProtocolError,
    encode_frame,
    recv_frame,
    send_frame,
    sha256_hex,
)


def test_roundtrip_via_socket():
    a, b = socket.socketpair()
    try:
        meta = {"transfer_id": "t1", "key": "dir/obj.bin", "idx": 3, "num_chunks": 8}
        payload = bytes(range(256)) * 40
        received = {}

        def reader():
            received["frame"] = recv_frame(b)

        # Read on a second thread: a socketpair buffer can be smaller than the
        # frame (macOS defaults to 8 KiB), so a blocking sendall before recv
        # would deadlock instead of exercising the round trip.
        thread = threading.Thread(target=reader, daemon=True)
        thread.start()
        try:
            send_frame(a, OP_CHUNK, meta, payload)
            thread.join(timeout=10)
            assert not thread.is_alive(), "recv never completed: frame deadlocked"
            assert "frame" in received, "reader thread failed"
            op, got_meta, got_payload = received["frame"]
            assert op == OP_CHUNK
            assert got_meta == meta
            assert got_payload == payload
            send_frame(b, OP_ACK, {"status": "ok"})
            op, ack, empty = recv_frame(a)
            assert op == OP_ACK and ack["status"] == "ok" and empty == b""
        finally:
            thread.join(timeout=1)
    finally:
        a.close()
        b.close()


def test_roundtrip_via_file_like():
    meta = {"idx": 0}
    frame = encode_frame(OP_CHUNK, meta, b"hello")
    op, got_meta, payload = recv_frame(io.BytesIO(frame))
    assert (op, got_meta, payload) == (OP_CHUNK, meta, b"hello")


def test_multiple_frames_on_one_stream():
    a, b = socket.socketpair()
    try:
        for i in range(5):
            send_frame(a, OP_CHUNK, {"idx": i}, b"x" * (i + 1))
        for i in range(5):
            op, meta, payload = recv_frame(b)
            assert meta["idx"] == i and payload == b"x" * (i + 1)
    finally:
        a.close()
        b.close()


def test_bad_magic():
    frame = bytearray(encode_frame(OP_CHUNK, {}))
    frame[0:4] = b"XXXX"
    with pytest.raises(ProtocolError):
        recv_frame(io.BytesIO(bytes(frame)))


def test_truncated_stream():
    frame = encode_frame(OP_CHUNK, {"idx": 1}, b"abcdef")
    with pytest.raises(ProtocolError):
        recv_frame(io.BytesIO(frame[:-2]))


def test_sha256():
    assert sha256_hex(b"") == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"