"""查询裁剪、身份及进程配置的行为回归。"""
import json
import pytest
import httpx
from backend.services.detail_query import raw_parameters
from backend.services.collect_gate import CollectGate
from backend.tap.stream_budget import AdmissionError
from backend.tap.stream_client import StreamClient

from datetime import datetime, timezone

from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline, RawPoint


def _raw_pipeline(outputs: dict[str, str]) -> ChartPipeline:
    """窗口 (0, 10) 的 raw 图管线（v1 逐点包络行为的 v2 等价入口）。"""
    chart = ChartRequest.model_validate(
        {
            "chart_id": "integration",
            "outputs": outputs,
            "from": datetime.fromtimestamp(0, timezone.utc).isoformat(),
            "to": datetime.fromtimestamp(10, timezone.utc).isoformat(),
            "mode": "raw",
        }
    )
    return ChartPipeline(chart, max_points=None, since=None, cluster="")


def test_duplicate_when_same_host_timestamp_is_replayed() -> None:
    # 给定：同一 (identity, timestamp) 采样先到。
    transformer = _raw_pipeline({"job_cpu": "resources"})
    point = RawPoint(collector="cpumem", time="1970-01-01T00:00:02Z", host="a", data={"summary": {"cpuPercent": 7}})
    transformer.push(point)
    first = transformer.drain()
    # 当：完全相同的采样在后续批次重放，再收尾。
    transformer.push(point)
    replay = transformer.drain()
    chunks = transformer.finish()
    # 则：去重后重放不产生任何新的脏桶帧（去掉去重实现将在此断言上失败）。
    assert replay == []
    parsed = [json.loads(chunk) for chunk in chunks]
    # 且单点值精确为 7，min/max 两条包络各一份，身份仅 host=a。
    assert {item["data"]["entity"]["host"] for item in parsed} == {"a"}
    assert {item["data"]["aggregation"] for item in parsed} == {"min", "max"}
    frames = {item["data"]["aggregation"]: item["data"]["payload"] for item in parsed}
    assert [value for value in frames["min"]["value"] if value is not None] == [7]
    assert [value for value in frames["max"]["value"] if value is not None] == [7]
    assert first != [] and all(json.loads(chunk)["type"] == "section" for chunk in first)


def test_hosts_when_timestamps_overlap_remain_identifiable() -> None:
    # 给定：两台节点同一时刻。
    transformer = _raw_pipeline({"job_cpu": "resources"})
    for host in ("a", "b"):
        transformer.push(RawPoint(collector="cpumem", time="1970-01-01T00:00:02Z", host=host, data={"summary": {"cpuPercent": 7}}))
    # 当：完成转换。
    chunks = transformer.finish()
    # 则：实体键区分主机，不依赖时间戳覆盖。
    assert {json.loads(chunk)["data"]["entity"]["host"] for chunk in chunks} == {"a", "b"}


def test_incremental_when_since_is_present_bounds_query() -> None:
    params = raw_parameters({"job_cpu": "resources"}, ("2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"), "2026-01-01T23:59:00Z")
    assert params["from"] == "2026-01-01T23:58:00+00:00"
    assert params["collector"] == "cpumem"
    assert params["fields"] == "data.summary.cpuPercent"


def test_collect_when_inflight_rejects_duplicate_and_releases() -> None:
    gate = CollectGate()
    with gate.enter("c", "j"):
        with pytest.raises(AdmissionError):
            with gate.enter("c", "j"):
                pytest.fail("duplicate admitted")
        with gate.enter("c", "other"):
            with pytest.raises(AdmissionError):
                with gate.enter("c", "third"):
                    pytest.fail("capacity exceeded")
    with gate.enter("c", "j"):
        assert len(gate.active) == 1


def test_cursor_when_workers_share_key_can_resume(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("JOBLENS_STREAM_CURSOR_KEY", "x" * 32)
    left = StreamClient(httpx.AsyncClient())
    right = StreamClient(httpx.AsyncClient())
    token = left.cursors.seal("pit", "scope")
    assert right.cursors.open(token, "scope") == "pit"
    assert right.cursor_scope == "shared_key"
