"""详情 TAP 分支并发：分支必须重叠、且合并输出与串行逐字一致。

覆盖：
- 有界并发确实让分支在时间上重叠（fake client 记录最大并发数）；
- 聚合输出（唯一 meta、各分支记录顺序、聚合 Done）与 concurrency=1 的
  串行路径等价；
- 上游 Error 触发兄弟分支取消并向上抛出。
"""
import os
import sys
from collections.abc import AsyncIterator
from typing import Any

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import anyio
import pytest

from backend.services.detail_collectors import collector_messages
from backend.services.detail_models import ChartRequest, DetailSelection
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamQuery
from backend.tap.stream_protocol import Done, Error, ErrorData, Message, Meta, Records

COLLECTORS = {
    "cpumem": {"job_cpu": "resources"},
    "new_io_usage": {"job_io_latency": "fileio"},
    "fs_metadata": {"job_fsmeta": "fsmetadata"},
}


def _selection() -> DetailSelection:
    outputs: dict[str, str] = {}
    for mapping in COLLECTORS.values():
        outputs.update(mapping)
    chart = ChartRequest.model_validate({
        "chart_id": "chart",
        "outputs": outputs,
        "from": "2026-01-01T00:00:00Z",
        "to": "2026-01-01T01:00:00Z",
        "bucket_width_ms": 60_000,
        "target_points": 30,
        "mode": "auto",
    })
    return DetailSelection(outputs=outputs, charts=(chart,))


def _query() -> StreamQuery:
    return StreamQuery(
        QueryIdentity("u", "c", "detail"),
        (
            ("cluster", "c"),
            ("from", "2026-01-01T00:00:00Z"),
            ("to", "2026-01-01T01:00:00Z"),
            ("job", "j"),
        ),
    )


def _branch_messages(collector: str, *, error: bool = False) -> list[Message]:
    records: list[dict[str, Any]] = [
        {
            "collector": collector,
            "cluster": "c",
            "host": "h",
            "time": f"2026-01-01T00:0{minute}:00Z",
            "data": {"summary": {"cpuPercent": minute}},
        }
        for minute in range(3, 0, -1)
    ]
    messages: list[Message] = [
        Meta(type="meta", data={}),
        Records(
            type="records",
            data={"records": records, "returned": len(records)},
        ),
    ]
    if error:
        messages.append(Error(type="error", data=ErrorData(kind="upstream", message="boom")))
    messages.append(Done(type="done", data={
        "complete": True, "truncated": False, "stop_reason": "exhausted",
        "returned": len(records),
    }))
    return messages


class _FakeClient:
    """按 branch 的 collector 回放预构消息，并记录并发峰值。"""

    def __init__(self, *, delay: float = 0.05, error_collector: str | None = None) -> None:
        self.delay = delay
        self.error_collector = error_collector
        self.active = 0
        self.max_active = 0

    async def messages(self, query: StreamQuery) -> AsyncIterator[Message]:
        collector = dict(query.params)["collector"]
        self.active += 1
        self.max_active = max(self.max_active, self.active)
        try:
            await anyio.sleep(self.delay)
            for message in _branch_messages(collector, error=collector == self.error_collector):
                yield message
        finally:
            self.active -= 1


def _collect(client: _FakeClient, selection: DetailSelection) -> list[tuple[str | None, Message]]:
    async def run() -> list[tuple[str | None, Message]]:
        collected: list[tuple[str | None, Message]] = []
        async for plan, message in collector_messages(client, _query(), selection):
            collected.append((plan.collector if plan is not None else None, message))
        return collected

    return anyio.run(run)


def _split(collected: list[tuple[str | None, Message]]) -> tuple[list[Message], dict[str, list[dict[str, Any]]], list[Done]]:
    metas = [message for _, message in collected if isinstance(message, Meta)]
    records: dict[str, list[dict[str, Any]]] = {}
    dones: list[Done] = []
    for plan_collector, message in collected:
        if isinstance(message, Records):
            assert plan_collector is not None
            records.setdefault(plan_collector, []).extend(message.data.records)
        elif isinstance(message, Done):
            assert plan_collector is None
            dones.append(message)
    return metas, records, dones


def test_parallel_branches_overlap_and_merge_equals_serial(monkeypatch: pytest.MonkeyPatch) -> None:
    selection = _selection()
    monkeypatch.setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "1")
    serial_client = _FakeClient()
    serial = _collect(serial_client, selection)

    monkeypatch.setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "3")
    parallel_client = _FakeClient()
    parallel = _collect(parallel_client, selection)

    assert serial_client.max_active == 1
    assert parallel_client.max_active >= 2, parallel_client.max_active

    serial_metas, serial_records, serial_dones = _split(serial)
    parallel_metas, parallel_records, parallel_dones = _split(parallel)

    assert len(serial_metas) == len(parallel_metas) == 1
    assert serial_records == parallel_records
    assert set(parallel_records) == set(COLLECTORS)
    assert len(serial_dones) == len(parallel_dones) == 1
    assert serial_dones[0].data.returned == parallel_dones[0].data.returned == 9
    assert parallel_dones[0].data.complete is True
    assert parallel[0][1].type == "meta", "wire 上 meta 必须先于 records"


def test_upstream_error_cancels_siblings_and_propagates(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "3")
    client = _FakeClient(error_collector="fs_metadata")

    async def run() -> None:
        async for _plan, _message in collector_messages(client, _query(), _selection()):
            pass

    with pytest.raises(Exception) as info:
        anyio.run(run)
    assert "upstream" in str(info.value)
    assert client.active == 0


class _TrackingClient:
    """记录每条 branch 的 messages 生成器开启/关闭次数；用 barrier 保证
    所有分支都进入后再产出消息，使提前 aclose 的断言确定性成立。"""

    def __init__(self) -> None:
        self.opened = 0
        self.closed = 0
        self.all_opened = None

    async def messages(self, query: StreamQuery) -> AsyncIterator[Message]:
        self.opened += 1
        if self.all_opened is None:
            self.all_opened = anyio.Event()
        if self.opened == len(COLLECTORS):
            self.all_opened.set()
        try:
            await self.all_opened.wait()
            for message in _branch_messages(dict(query.params)["collector"]):
                await anyio.sleep(0)
                yield message
        finally:
            self.closed += 1


def test_early_close_does_not_raise_and_releases_upstream(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """消费者取一条后 aclose，不得抛 BaseExceptionGroup，且释放所有上游分支。

    这是 4582224（并行分支）引入的回归的定点锁定：若 GeneratorExit 从
    yield 处穿透 anyio.create_task_group() 的 __aexit__，anyio 4.x 会把它
    收进 _exceptions 并聚合成 BaseExceptionGroup（CI 的 anyio 4.15.1 复现）。
    在 anyio 3.7.1 上该用例同样通过，只是不触发那里的聚合行为。
    """
    monkeypatch.setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "3")
    client = _TrackingClient()

    async def run() -> None:
        agen = collector_messages(client, _query(), _selection())
        _plan, message = await agen.__anext__()
        assert message.type == "meta"
        # 干净关闭：任何异常（尤其 BaseExceptionGroup）都会让本用例失败。
        await agen.aclose()

    anyio.run(run)
    assert client.opened == len(COLLECTORS)
    assert client.closed == client.opened, (client.opened, client.closed)
