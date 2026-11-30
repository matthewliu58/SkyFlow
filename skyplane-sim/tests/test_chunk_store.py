"""ChunkStore unit tests: out-of-order arrival, completion detection, in-order reassembly, cleanup."""

from skyplane_sim.chunk_store import ChunkStore


def test_out_of_order_reassembly(tmp_path):
    store = ChunkStore(tmp_path / "chunks")
    data = [b"aaaa", b"bbbb", b"cccc", b"dd"]
    store.register("t1", "dir/obj.bin", len(data))
    assert not store.is_complete("t1")
    for idx in (2, 0, 3, 1):  # save out of order
        store.save("t1", "dir/obj.bin", idx, data[idx])
    assert store.is_complete("t1")
    assert store.received_count("t1") == 4
    assert b"".join(store.iter_chunks("t1", "dir/obj.bin")) == b"".join(data)


def test_duplicate_chunk_idempotent(tmp_path):
    store = ChunkStore(tmp_path / "chunks")
    store.register("t1", "k", 2)
    store.save("t1", "k", 0, b"a")
    store.save("t1", "k", 0, b"a")  # duplicate delivery
    assert store.received_count("t1") == 1
    assert not store.is_complete("t1")
    store.save("t1", "k", 1, b"b")
    assert store.is_complete("t1")


def test_incomplete_not_complete(tmp_path):
    store = ChunkStore(tmp_path / "chunks")
    store.register("t1", "k", 3)
    store.save("t1", "k", 0, b"a")
    store.save("t1", "k", 2, b"c")
    assert not store.is_complete("t1")
    assert store.expected_count("t1") == 3


def test_cleanup(tmp_path):
    store = ChunkStore(tmp_path / "chunks")
    store.register("t1", "k", 1)
    store.save("t1", "k", 0, b"a")
    store.cleanup("t1")
    assert store.received_count("t1") == 0
    assert not (tmp_path / "chunks" / "t1").exists()


def test_keys_with_slashes_isolated(tmp_path):
    store = ChunkStore(tmp_path / "chunks")
    store.register("t1", "a/b.bin", 1)
    store.register("t1", "a/c.bin", 1)
    store.save("t1", "a/b.bin", 0, b"B")
    store.save("t1", "a/c.bin", 0, b"C")
    assert b"".join(store.iter_chunks("t1", "a/b.bin")) == b"B"
    assert b"".join(store.iter_chunks("t1", "a/c.bin")) == b"C"