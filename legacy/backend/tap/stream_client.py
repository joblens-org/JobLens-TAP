"""共享 HTTP 池与有界流消费；响应上下文始终由同一消费任务持有。"""

import json
import secrets
from collections.abc import AsyncGenerator, AsyncIterator
from contextlib import asynccontextmanager, contextmanager, nullcontext
from collections.abc import Iterator
from dataclasses import dataclass, replace
from hashlib import sha256
from typing import Literal, assert_never

import anyio
import httpx

from .stream_budget import Admission, AdmissionError, CompletedCache, QueryIdentity
from .stream_cursor import CursorCodec, CursorError
from .stream_config import StreamSettings
from .stream_protocol import (
    Done,
    Error,
    Message,
    Meta,
    Ping,
    Records,
    StreamProtocolError,
    encode,
    parse_messages,
)


@dataclass(frozen=True, slots=True)
class StreamQuery:
    identity: QueryIdentity
    params: tuple[tuple[str, str], ...]
    max_records: int = 100000
    scope: str = ""
    endpoint: Literal["/data/raw/stream", "/data/timeseries/stream"] = "/data/raw/stream"
    lease: str = ""


class StreamClient:
    def __init__(self, client: httpx.AsyncClient) -> None:
        self.client = client
        self.settings = StreamSettings()
        self.admission = Admission(total=self.settings.total, agent=min(self.settings.agent, self.settings.total - 1), subject=self.settings.subject, cluster=self.settings.cluster)
        self.cache = CompletedCache()
        key = self.settings.cursor_key.get_secret_value()
        if key and len(key.encode()) < 32:
            raise CursorError()
        self.cursors = CursorCodec(key.encode() if key else secrets.token_bytes(32), self.settings.cursor_ttl)
        self.cursor_scope = "shared_key" if key else "process_local"
        self.inflight: set[str] = set()
        self.leases: dict[str, QueryIdentity] = {}
        self.lease_usage: dict[str, tuple[int, int]] = {}
        self.total_timeout = self.settings.total_timeout
        self.max_line = self.settings.max_line
        self.max_bytes = self.settings.max_bytes

    @contextmanager
    def reserve(self, query: StreamQuery) -> Iterator[StreamQuery]:
        key = cache_key(query)
        if key in self.inflight:
            raise AdmissionError()
        with self.admission.enter(query.identity):
            lease = secrets.token_hex(16)
            self.inflight.add(key)
            self.leases[lease] = query.identity
            self.lease_usage[lease] = (0, 0)
            try:
                yield replace(query, lease=lease)
            finally:
                del self.leases[lease]
                del self.lease_usage[lease]
                self.inflight.remove(key)

    async def messages(self, query: StreamQuery) -> AsyncGenerator[Message, None]:
        seen_meta = False
        terminal: Done | None = None
        returned = 0
        size = 0
        key = cache_key(query)
        leased = bool(query.lease)
        if leased and self.leases.get(query.lease) != query.identity:
            raise AdmissionError()
        if not leased and key in self.inflight:
            raise AdmissionError()
        if not leased:
            self.inflight.add(key)
        try:
            with nullcontext() if leased else self.admission.enter(query.identity):
                with anyio.fail_after(self.total_timeout):
                    params = dict(query.params)
                    cursor = params.pop("cursor", "") if query.endpoint == "/data/raw/stream" else ""
                    async with self.client.stream(
                        "POST" if cursor else "GET", query.endpoint, params=params,
                        json={"cursor": cursor} if cursor else None,
                    ) as response:
                        response.raise_for_status()
                        if "application/x-ndjson" not in response.headers.get(
                            "content-type", ""
                        ):
                            raise StreamProtocolError("content_type")
                        async for message in parse_messages(
                            response.aiter_bytes(), self.max_line
                        ):
                            if terminal is not None:
                                raise StreamProtocolError("message_after_done")
                            # 一次编码同时用于流总量与租约记账（此前各编码一次）
                            encoded_size = len(encode(message))
                            size += encoded_size
                            # 记录/字节预算只约束 raw 原始记录流：timeseries 的
                            # returned 是聚合桶数，不应挤占原始记录配额。
                            if leased and query.endpoint == "/data/raw/stream":
                                used_bytes, used_records = self.lease_usage[query.lease]
                                used_bytes += encoded_size
                                if isinstance(message, Records):
                                    used_records += message.data.returned
                                self.lease_usage[query.lease] = (used_bytes, used_records)
                                if used_bytes > self.max_bytes or used_records > query.max_records:
                                    raise StreamProtocolError("logical_request_budget")
                            if size > self.max_bytes:
                                raise StreamProtocolError("byte_budget")
                            match message:
                                case Meta():
                                    if seen_meta:
                                        raise StreamProtocolError("duplicate_meta")
                                    seen_meta = True
                                case Records():
                                    if not seen_meta or message.data.returned != len(
                                        message.data.records
                                    ):
                                        raise StreamProtocolError("records_contract")
                                    returned += message.data.returned
                                    if returned > query.max_records:
                                        raise StreamProtocolError("record_budget")
                                case Done():
                                    if (
                                        not seen_meta
                                        or message.data.returned != returned
                                    ):
                                        raise StreamProtocolError("done_count")
                                    if message.data.complete and (
                                        message.data.truncated
                                        or message.data.failed_clusters
                                    ):
                                        raise StreamProtocolError("inconsistent_done")
                                    terminal = message
                                    continue
                                case Error():
                                    raise StreamProtocolError(message.data.kind)
                                case Ping():
                                    continue
                                case unreachable:
                                    assert_never(unreachable)
                            yield message
                        if terminal is None:
                            raise StreamProtocolError("missing_done")
                        yield terminal
        finally:
            if not leased:
                self.inflight.discard(key)


@asynccontextmanager
async def stream_lifespan(base_url: str) -> AsyncIterator[StreamClient]:
    async with httpx.AsyncClient(
        base_url=base_url,
        timeout=httpx.Timeout(connect=5, read=StreamSettings().read_timeout, write=10, pool=1),
        limits=httpx.Limits(
            max_connections=12, max_keepalive_connections=12, keepalive_expiry=30
        ),
        headers={"Accept": "application/x-ndjson", "Accept-Encoding": "identity"},
        follow_redirects=False,
    ) as client:
        yield StreamClient(client)


def cache_key(query: StreamQuery) -> str:
    return sha256(
        json.dumps(
            [
                query.identity.subject,
                query.identity.cluster,
                query.identity.lane,
                query.params,
                query.max_records,
                query.scope,
                query.endpoint,
            ],
            separators=(",", ":"),
        ).encode()
    ).hexdigest()
