"""ChunkStore: simplified port of skyplane/gateway/chunk_store.py.

Disk-backed chunk state on the destination gateway: register expected count,
accept out-of-order chunks, detect completion, read back in order.
"""

import hashlib
import shutil
import threading
from pathlib import Path


class ChunkStore:
    def __init__(self, root):
        self.root = Path(root)
        self.root.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        # transfer_id -> {"key": str, "expected": int, "received": set(idx)}
        self._transfers = {}

    def _key_dir(self, transfer_id: str, key: str) -> Path:
        # Object keys may contain path separators; use a hash for the directory name
        digest = hashlib.sha1(key.encode("utf-8")).hexdigest()[:16]
        return self.root / transfer_id / digest

    def register(self, transfer_id: str, key: str, num_chunks: int) -> None:
        with self._lock:
            state = self._transfers.setdefault(
                transfer_id, {"key": key, "expected": num_chunks, "received": set()}
            )
            state["expected"] = num_chunks

    def save(self, transfer_id: str, key: str, idx: int, data: bytes) -> Path:
        directory = self._key_dir(transfer_id, key)
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / f"{idx:08d}.chunk"
        path.write_bytes(data)
        with self._lock:
            state = self._transfers.setdefault(
                transfer_id, {"key": key, "expected": None, "received": set()}
            )
            state["received"].add(idx)
        return path

    def received_count(self, transfer_id: str) -> int:
        with self._lock:
            state = self._transfers.get(transfer_id)
            return len(state["received"]) if state else 0

    def expected_count(self, transfer_id: str):
        with self._lock:
            state = self._transfers.get(transfer_id)
            return state["expected"] if state else None

    def is_complete(self, transfer_id: str) -> bool:
        with self._lock:
            state = self._transfers.get(transfer_id)
            if not state or state["expected"] is None:
                return False
            return len(state["received"]) >= state["expected"]

    def iter_chunks(self, transfer_id: str, key: str):
        """Yield all chunks in idx order (generator, avoids materializing the whole object)."""
        expected = self.expected_count(transfer_id)
        if expected is None:
            raise ValueError(f"transfer {transfer_id} not registered")
        directory = self._key_dir(transfer_id, key)
        for idx in range(expected):
            yield (directory / f"{idx:08d}.chunk").read_bytes()

    def cleanup(self, transfer_id: str) -> None:
        with self._lock:
            self._transfers.pop(transfer_id, None)
        shutil.rmtree(self.root / transfer_id, ignore_errors=True)