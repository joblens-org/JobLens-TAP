"""流边界回归：网络分块不是消息边界。"""
import importlib

import anyio
import pytest
import httpx

from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery
from backend.tap.stream_protocol import StreamProtocolError


def test_parser_when_utf8_split_preserves_precision() -> None:
    # 给定：逐字节传输，包含大整数。
    module = importlib.import_module("backend.tap.stream_protocol")
    wire = '{"type":"records","data":{"records":[{"name":"中文","n":9007199254740993}],"returned":1}}\n'

    async def run() -> None:
        async def chunks():
            for byte in wire.encode():
                yield bytes([byte])
        # 当：增量解析。
        messages = [message async for message in module.parse_messages(chunks(), 1024)]
        # 则：不损失整数精度及中文。
        assert messages[0].data.records[0]["n"] == 9007199254740993
        assert messages[0].data.records[0]["name"] == "中文"
    anyio.run(run)


def test_parser_when_line_exceeds_budget_rejects() -> None:
    module = importlib.import_module("backend.tap.stream_protocol")

    async def run() -> None:
        # 给定：永不换行的上游。
        async def chunks():
            yield b"x" * 33
        # 当/则：达到行预算立即拒绝。
        with pytest.raises(module.StreamProtocolError):
            async for _ in module.parse_messages(chunks(), 32):
                pytest.fail("不应产生消息")
    anyio.run(run)


def test_admission_when_agent_full_reserves_detail() -> None:
    # 给定：两个槽位，一个保留给交互请求。
    module = importlib.import_module("backend.tap.stream_budget")
    gate = module.Admission(total=2, agent=1, subject=2, cluster=2)
    first = module.QueryIdentity("agent-a", "cluster", "agent")
    second = module.QueryIdentity("detail-b", "cluster", "detail")
    # 当/则：批量过载不影响 detail。
    with gate.enter(first):
        with pytest.raises(module.AdmissionError):
            with gate.enter(module.QueryIdentity("agent-c", "cluster", "agent")):
                pytest.fail("批量容量必须保留")
        with gate.enter(second):
            assert gate.active == 2
    assert gate.active == 0


@pytest.mark.parametrize("tail,kind", [
    (b"", "missing_done"),
    (b'{"type":"done","data":{"complete":true,"truncated":true,"stop_reason":"limit","returned":0}}\n', "inconsistent_done"),
    (b'{"type":"done","data":{"complete":true,"truncated":false,"stop_reason":"done","returned":1}}\n', "done_count"),
])
def test_stream_when_invalid_completion_releases_capacity(tail: bytes, kind: str) -> None:
    async def run() -> None:
        transport = httpx.MockTransport(lambda request: httpx.Response(
            200, headers={"content-type": "application/x-ndjson"},
            content=b'{"type":"meta","data":{}}\n' + tail,
        ))
        async with httpx.AsyncClient(transport=transport, base_url="http://tap") as http:
            client = StreamClient(http)
            query = StreamQuery(QueryIdentity("user", "cluster", "agent"), ())
            with pytest.raises(StreamProtocolError, match=kind):
                async for _ in client.messages(query):
                    pass
            assert client.admission.active == 0
    anyio.run(run)
