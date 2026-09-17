from collections.abc import AsyncIterator

import anyio
import httpx
import pytest

from backend.api.streaming import raw_stream
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.stream_protocol import StreamProtocolError


META = b'{"type":"meta","data":{}}\n'
DONE = b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"exhausted","returned":0}}\n'


@pytest.mark.parametrize("split", [False, True])
@pytest.mark.parametrize("tail", [
    b'{"type":"error","data":{"kind":"late","message":"failed"}}\n',
    DONE,
    b'{"type":"records","data":{"records":[],"returned":0}}\n',
])
def test_terminal_when_trailing_message_never_commits_cache(split: bool, tail: bytes) -> None:
    async def run() -> None:
        # 给定：done后还有消息，可能在同一个网络块内。
        class Wire(httpx.AsyncByteStream):
            async def __aiter__(self) -> AsyncIterator[bytes]:
                if split:
                    yield META + DONE
                    yield tail
                else:
                    yield META + DONE + tail
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, stream=Wire())), base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("a", "c", "agent"), ())
            delivered: list[bytes] = []
            # 当：消费整个原始转发流。
            with pytest.raises(StreamProtocolError, match="message_after_done"):
                async for chunk in raw_stream(client, query):
                    delivered.append(chunk)
            # 则：终态未提交、未缓存，容量释放。
            assert all(b'"type":"done"' not in chunk for chunk in delivered)
            assert client.cache.bytes == 0
            assert client.admission.active == 0
    anyio.run(run)


def test_terminal_when_connection_aborts_after_done_is_not_success() -> None:
    async def run() -> None:
        class Wire(httpx.AsyncByteStream):
            async def __aiter__(self) -> AsyncIterator[bytes]:
                yield META + DONE
                raise httpx.RemoteProtocolError("incomplete chunked body")
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda request: httpx.Response(200, headers={"content-type": "application/x-ndjson"}, stream=Wire())), base_url="http://tap") as http:
            client = StreamClient(http)
            delivered: list[bytes] = []
            with pytest.raises(httpx.RemoteProtocolError):
                async for chunk in raw_stream(client, StreamQuery(QueryIdentity("a", "c", "agent"), ())):
                    delivered.append(chunk)
            assert all(b'"type":"done"' not in chunk for chunk in delivered)
            assert client.cache.bytes == 0
    anyio.run(run)
