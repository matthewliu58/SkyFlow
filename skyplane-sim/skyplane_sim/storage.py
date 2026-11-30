"""Object store abstraction and backends.

Simplified counterpart of skyplane/obj_store: list / size / read_range / write.
- S3Store:    ranged GET parallel reads + Multipart Upload parallel writes
- GCSStore:   ranged blob reads + parallel temp-part uploads + server-side compose
- LocalStore: local directory (tests / local demos)
Credentials come from the boto3 / google-cloud-storage default chains (IAM role /
ADC); never store keys in the config file.
"""

import os
import uuid
from abc import ABC, abstractmethod
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

MB = 1024 * 1024


def _bounded_map(fn, iterable, limit):
    """Bounded-concurrency map: at most `limit` in-flight tasks, results yielded in
    input order, so all chunks are never materialized in memory at once."""
    with ThreadPoolExecutor(max_workers=limit) as pool:
        pending = []
        for item in iterable:
            pending.append(pool.submit(fn, item))
            if len(pending) >= limit:
                yield pending.pop(0).result()
        for future in pending:
            yield future.result()


class ObjectStore(ABC):
    @abstractmethod
    def list(self, prefix: str):
        """Return [(key, size)]."""

    @abstractmethod
    def size(self, key: str) -> int:
        ...

    @abstractmethod
    def read_range(self, key: str, offset: int, length: int) -> bytes:
        ...

    @abstractmethod
    def write(self, key: str, chunks, num_chunks: int) -> None:
        """`chunks` is an iterable of chunk bytes in order."""


class LocalStore(ObjectStore):
    def __init__(self, root):
        self.root = Path(root)
        self.root.mkdir(parents=True, exist_ok=True)

    def list(self, prefix: str):
        result = []
        for dirpath, _, filenames in os.walk(self.root):
            for name in filenames:
                path = Path(dirpath) / name
                key = path.relative_to(self.root).as_posix()
                if key.startswith(prefix):
                    result.append((key, path.stat().st_size))
        return sorted(result)

    def size(self, key: str) -> int:
        return (self.root / key).stat().st_size

    def read_range(self, key: str, offset: int, length: int) -> bytes:
        with open(self.root / key, "rb") as f:
            f.seek(offset)
            return f.read(length)

    def write(self, key: str, chunks, num_chunks: int) -> None:
        path = self.root / key
        path.parent.mkdir(parents=True, exist_ok=True)
        with open(path, "wb") as f:
            for chunk in chunks:
                f.write(chunk)


class S3Store(ObjectStore):
    def __init__(self, bucket, region=None, num_connections=8):
        import boto3

        self.bucket = bucket
        self.num_connections = num_connections
        self.client = boto3.client("s3", region_name=region)

    def list(self, prefix: str):
        result = []
        paginator = self.client.get_paginator("list_objects_v2")
        for page in paginator.paginate(Bucket=self.bucket, Prefix=prefix):
            for obj in page.get("Contents", []):
                result.append((obj["Key"], obj["Size"]))
        return result

    def size(self, key: str) -> int:
        return self.client.head_object(Bucket=self.bucket, Key=key)["ContentLength"]

    def read_range(self, key: str, offset: int, length: int) -> bytes:
        if length == 0:
            return b""
        resp = self.client.get_object(
            Bucket=self.bucket, Key=key, Range=f"bytes={offset}-{offset + length - 1}"
        )
        return resp["Body"].read()

    def write(self, key: str, chunks, num_chunks: int) -> None:
        if num_chunks <= 1:
            data = b"".join(chunks)
            self.client.put_object(Bucket=self.bucket, Key=key, Body=data)
            return
        # Multi-part upload (note: every part except the last must be >= 5MB on S3,
        # hence the 8MB default chunk_size_mb)
        upload_id = self.client.create_multipart_upload(Bucket=self.bucket, Key=key)["UploadId"]
        try:
            parts = []

            def upload_part(item):
                idx, data = item
                resp = self.client.upload_part(
                    Bucket=self.bucket, Key=key, UploadId=upload_id, PartNumber=idx + 1, Body=data
                )
                return {"ETag": resp["ETag"], "PartNumber": idx + 1}

            for part in _bounded_map(upload_part, enumerate(chunks), self.num_connections):
                parts.append(part)
            self.client.complete_multipart_upload(
                Bucket=self.bucket, Key=key, UploadId=upload_id, MultipartUpload={"Parts": parts}
            )
        except Exception:
            self.client.abort_multipart_upload(Bucket=self.bucket, Key=key, UploadId=upload_id)
            raise


class GCSStore(ObjectStore):
    COMPOSE_LIMIT = 32  # GCS composes at most 32 components per request

    def __init__(self, bucket, num_connections=8):
        from google.cloud import storage

        self.num_connections = num_connections
        self.bucket = storage.Client().bucket(bucket)

    def list(self, prefix: str):
        return [(blob.name, blob.size) for blob in self.bucket.list_blobs(prefix=prefix)]

    def size(self, key: str) -> int:
        blob = self.bucket.get_blob(key)
        if blob is None:
            raise FileNotFoundError(key)
        return blob.size

    def read_range(self, key: str, offset: int, length: int) -> bytes:
        if length == 0:
            return b""
        blob = self.bucket.blob(key)
        return blob.download_as_bytes(start=offset, end=offset + length - 1)

    def _upload_part(self, key, idx, data, run_id):
        blob = self.bucket.blob(f"{key}.skps-part.{run_id}.{idx}")
        blob.upload_from_string(data)
        return blob

    def write(self, key: str, chunks, num_chunks: int) -> None:
        if num_chunks <= 1:
            self.bucket.blob(key).upload_from_string(b"".join(chunks))
            return
        # Upload temp parts in parallel, then compose server-side (layered compose
        # when > 32 parts), and finally delete all temp blobs
        run_id = uuid.uuid4().hex[:8]
        parts = list(
            _bounded_map(
                lambda item: self._upload_part(key, item[0], item[1], run_id),
                enumerate(chunks),
                self.num_connections,
            )
        )
        temp_blobs = list(parts)
        try:
            level = 0
            while len(parts) > self.COMPOSE_LIMIT:
                merged = []
                for start in range(0, len(parts), self.COMPOSE_LIMIT):
                    group = parts[start : start + self.COMPOSE_LIMIT]
                    target = self.bucket.blob(f"{key}.skps-merge.{run_id}.{level}.{start}")
                    target.compose(group)
                    merged.append(target)
                    temp_blobs.extend(group)
                parts = merged
                level += 1
            self.bucket.blob(key).compose(parts)
            temp_blobs.extend(parts)
        finally:
            for blob in temp_blobs:
                try:
                    blob.delete()
                except Exception:
                    pass


def make_store(desc: dict) -> ObjectStore:
    """Build a store backend from a descriptor: {"type": "s3"|"gcs"|"local", ...}"""
    store_type = desc["type"]
    if store_type == "local":
        return LocalStore(desc["root"])
    if store_type == "s3":
        return S3Store(desc["bucket"], region=desc.get("region"))
    if store_type == "gcs":
        return GCSStore(desc["bucket"])
    raise ValueError(f"unsupported store type: {store_type}")