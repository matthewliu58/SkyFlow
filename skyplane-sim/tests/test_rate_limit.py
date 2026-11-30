"""Rate limiter tests: aggregate cap semantics, burst handling, daemon wiring.

The cap must behave like rclone --bwlimit: one bucket shared by every
connection and every object, so N parallel streams do not multiply the rate.
"""

import threading
import time

import pytest

from skyplane_sim.config import Config, VMConfig
from skyplane_sim.daemon import Daemon
from skyplane_sim.operators import TokenBucket


def test_reject_non_positive_rate():
    with pytest.raises(ValueError):
        TokenBucket(0)
    with pytest.raises(ValueError):
        TokenBucket(-5)


def test_reject_non_positive_burst():
    with pytest.raises(ValueError):
        TokenBucket(1_000_000, burst_bytes=0)


def test_full_bucket_sends_burst_immediately():
    bucket = TokenBucket(1_000_000)  # 1 MB/s, 1s burst allowance
    started = time.monotonic()
    bucket.acquire(1_000_000)
    assert time.monotonic() - started < 0.05


def test_steady_state_matches_configured_rate():
    rate = 10_000_000
    bucket = TokenBucket(rate, burst_bytes=200_000)
    bucket.acquire(200_000)  # drain the burst; measure steady state only
    started = time.monotonic()
    for _ in range(20):
        bucket.acquire(100_000)  # 2 MB total -> 0.2s at 10 MB/s
    elapsed = time.monotonic() - started
    assert elapsed == pytest.approx(2_000_000 / rate, rel=0.35)


def test_cap_is_aggregate_across_threads():
    rate = 5_000_000
    bucket = TokenBucket(rate)
    bucket.acquire(rate)  # drain the burst
    per_chunk = 50_000
    threads_n = 4
    chunks_per_thread = 10

    def worker():
        for _ in range(chunks_per_thread):
            bucket.acquire(per_chunk)

    started = time.monotonic()
    workers = [threading.Thread(target=worker) for _ in range(threads_n)]
    for thread in workers:
        thread.start()
    for thread in workers:
        thread.join()
    elapsed = time.monotonic() - started

    total = threads_n * chunks_per_thread * per_chunk  # 2 MB
    # Parallel streams share one bucket, so wall time cannot beat total/rate.
    assert elapsed >= total / rate * 0.9


def test_chunk_larger_than_burst_does_not_stall():
    bucket = TokenBucket(1_000_000, burst_bytes=10_000)
    started = time.monotonic()
    bucket.acquire(200_000)  # 20x the configured burst
    elapsed = time.monotonic() - started
    assert elapsed == pytest.approx(0.2, abs=0.15)


def test_daemon_shares_one_bucket_per_rate(tmp_path):
    config = Config(
        vms=[
            VMConfig(
                name="solo",
                host="127.0.0.1",
                roles=["src_gateway", "dst_gateway", "relay"],
            )
        ]
    )
    daemon = Daemon(config, "solo", chunk_dir=tmp_path)

    first = daemon._rate_limiter(4)
    assert first is daemon._rate_limiter(4)  # same rate -> same bucket
    assert daemon._rate_limiter(8) is not first
    assert daemon._rate_limiter(0) is None
    assert daemon._rate_limiter(None) is None
