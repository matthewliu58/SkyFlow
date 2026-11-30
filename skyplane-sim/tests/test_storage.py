"""LocalStore unit tests + make_store dispatch. S3/GCS backends need real
credentials and are intentionally not covered here."""

import pytest

from skyplane_sim.storage import LocalStore, make_store


def test_list_and_prefix(tmp_path):
    (tmp_path / "sub").mkdir()
    (tmp_path / "a.bin").write_bytes(b"123")
    (tmp_path / "sub" / "b.bin").write_bytes(b"45678")
    store = LocalStore(tmp_path)
    assert store.list("") == [("a.bin", 3), ("sub/b.bin", 5)]
    assert store.list("sub/") == [("sub/b.bin", 5)]


def test_read_range(tmp_path):
    (tmp_path / "a.bin").write_bytes(bytes(range(100)))
    store = LocalStore(tmp_path)
    assert store.size("a.bin") == 100
    assert store.read_range("a.bin", 10, 5) == bytes(range(10, 15))
    assert store.read_range("a.bin", 98, 10) == bytes(range(98, 100))
    assert store.read_range("a.bin", 0, 0) == b""


def test_write_multichunk(tmp_path):
    store = LocalStore(tmp_path)
    store.write("out/dir.bin", iter([b"aa", b"bb", b"cc"]), num_chunks=3)
    assert (tmp_path / "out" / "dir.bin").read_bytes() == b"aabbcc"


def test_write_empty(tmp_path):
    store = LocalStore(tmp_path)
    store.write("empty.bin", iter([b""]), num_chunks=1)
    assert (tmp_path / "empty.bin").read_bytes() == b""


def test_make_store_local(tmp_path):
    store = make_store({"type": "local", "root": str(tmp_path)})
    assert isinstance(store, LocalStore)


def test_make_store_unknown():
    with pytest.raises(ValueError):
        make_store({"type": "ftp"})