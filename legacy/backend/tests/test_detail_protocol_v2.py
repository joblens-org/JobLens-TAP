"""详情协议 v2 契约测试：版本常量单一来源、additive 字段与 v1 容忍解析。

覆盖三条红线：
1. v2 meta 携带 protocol_version == PROTOCOL_VERSION 与请求派生字段，
   且不删除任何 v1 required 键（sources/zero_policy/histogram_mode 不动）。
2. section 事件 type == "section"、aggregation ∈ {min, max, raw}（枚举不变）。
3. 严格 v1 验证器（内联，等价于前端 detailStream.ts v1 分支的 required 键集，
   未知额外键容忍）仍能解析 v2 输出与 v1 基线 fixtures（stale_state 防回归）。

注：验证器不检查 protocol_version 的具体数值（v1 前端为 z.literal(1)，由
todo #10 改为 union），只检查其存在与类型；v1/v2 数值分别在各测试中钉死。
"""
import json
import re
from datetime import datetime, timezone
from pathlib import Path

import anyio
import httpx

from backend.services.detail_metadata import detail_metadata
from backend.services.detail_protocol import (
    AGGREGATION_VALUES,
    META_BUCKET_WIDTH_MS,
    META_CHART_ID,
    META_REPRESENTATION,
    META_TAIL_INCOMPLETE,
    META_TARGET_POINTS,
    PROTOCOL_VERSION,
)
from backend.services.detail_models import ChartRequest
from backend.services.stream_detail import ChartPipeline, DetailSelection, RawPoint
from backend.tap.stream_budget import QueryIdentity
from backend.tap.stream_client import StreamClient, StreamQuery

FIXTURE_DIR = Path(__file__).parent / "fixtures" / "detail_v1"
_OUTPUT_PATTERN = re.compile(r"job_[a-zA-Z0-9_]+")
_V1_EVENT_TYPES = {"meta", "section", "error", "done"}


def _is_timestamp(value: object) -> bool:
    try:
        datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    except (ValueError, TypeError):
        return False
    return True


def validate_v1_frame(frame: object) -> dict:
    """内联最小 v1 信封验证器（前端 detailStream.ts v1 schema 的 Python 副本）。

    只校验 v1 required 键的存在与形状，未知额外键一律容忍——这是
    additive-only 契约红线的可执行形式：v2 若删除/改名/漂移任何 v1
    required 键，此函数立即抛 AssertionError。
    """
    assert isinstance(frame, dict) and set(frame) == {"type", "data"}
    kind, data = frame["type"], frame["data"]
    assert kind in _V1_EVENT_TYPES, f"未知事件类型（红线：不新增事件类型）: {kind}"
    assert isinstance(data, dict)
    if kind == "meta":
        assert isinstance(data["protocol_version"], int)
        assert _is_timestamp(data["from"])
        assert _is_timestamp(data["to"])
    elif kind == "section":
        assert isinstance(data["output"], str) and _OUTPUT_PATTERN.fullmatch(data["output"])
        assert isinstance(data["section"], str)
        assert data["mode"] in ("merge", "replace")
        entity = data["entity"]
        assert isinstance(entity, dict)
        for key in ("collector", "cluster", "host"):
            assert isinstance(entity[key], str)
        if "aggregation" in data:  # zod default("raw")：键可缺省，存在则必属枚举
            assert data["aggregation"] in AGGREGATION_VALUES
        if "statistics_only" in data:
            assert isinstance(data["statistics_only"], bool)
        payload = data["payload"]
        assert isinstance(payload, dict)
        stamps = payload.get("timestamp")
        assert isinstance(stamps, list) and all(_is_timestamp(stamp) for stamp in stamps)
    elif kind == "done":
        assert isinstance(data["complete"], bool)
        assert isinstance(data["truncated"], bool)
        assert isinstance(data["stop_reason"], str)
        assert isinstance(data["returned"], int) and data["returned"] >= 0
        if "covered_until" in data:
            assert _is_timestamp(data["covered_until"])
    else:  # error
        assert isinstance(data["kind"], str)
        assert isinstance(data["message"], str)
    return frame


def _query() -> StreamQuery:
    return StreamQuery(
        QueryIdentity("u", "c", "detail"),
        (("from", "2026-01-01T00:00:00Z"), ("to", "2026-01-01T00:01:00Z"), ("job", "j")),
    )


def test_protocol_version_pinned_to_v2_and_enum_frozen() -> None:
    assert PROTOCOL_VERSION == 2
    assert AGGREGATION_VALUES == ("min", "max", "raw")


def test_v2_meta_carries_request_derived_fields() -> None:
    client = StreamClient(httpx.AsyncClient())
    selection = DetailSelection(outputs={"job_cpu": "resources"}, max_points=779)
    meta = detail_metadata(client, _query(), selection)
    assert meta["protocol_version"] == PROTOCOL_VERSION
    # 请求派生、meta 时可知的字段
    assert meta[META_TARGET_POINTS] == 779
    assert META_BUCKET_WIDTH_MS in meta and meta[META_BUCKET_WIDTH_MS] is None  # populated by todo #6
    # representation / tail_incomplete 由流式管线决定（todo #6），meta 时不得出现
    assert META_REPRESENTATION not in meta
    assert META_TAIL_INCOMPLETE not in meta
    # chart_id 在 v1 请求中不可知，不 emit
    assert META_CHART_ID not in meta
    # v1 required 键全部保留（不可删除/改名）
    for key in (
        "from", "to", "query_clusters", "identity_schema", "cluster_identity",
        "snapshot_atomic", "snapshot_scope", "sources", "scalar_source",
        "zero_policy", "histogram_mode",
    ):
        assert key in meta, key
    # v2 决策：IOPS 前驱差分已随单遍管线移除，描述该语义的
    # iops_without_predecessor 不再发出（detail-pipeline-performance）。
    assert "iops_without_predecessor" not in meta
    assert isinstance(meta["sources"]["job_cpu"], dict)
    assert meta["zero_policy"] == "per_output_sources"
    assert meta["histogram_mode"] == "cumulative"


def test_v2_meta_without_max_points_emits_none() -> None:
    client = StreamClient(httpx.AsyncClient())
    meta = detail_metadata(client, _query(), DetailSelection(outputs={"job_cpu": "resources"}))
    assert meta["protocol_version"] == PROTOCOL_VERSION
    assert meta[META_TARGET_POINTS] is None


def test_v1_validator_parses_real_v2_meta() -> None:
    client = StreamClient(httpx.AsyncClient())
    meta = detail_metadata(client, _query(), DetailSelection(outputs={"job_cpu": "resources"}, max_points=2))
    frame = {"type": "meta", "data": meta}
    validate_v1_frame(frame)
    assert frame["data"]["protocol_version"] == PROTOCOL_VERSION


def test_section_events_keep_type_and_aggregation_enum() -> None:
    chart = ChartRequest.model_validate(
        {
            "chart_id": "protocol",
            "outputs": {"job_net": "network", "job_io": "fileio"},
            "from": datetime.fromtimestamp(0, timezone.utc).isoformat(),
            "to": datetime.fromtimestamp(100, timezone.utc).isoformat(),
            "mode": "raw",
        }
    )
    transformer = ChartPipeline(chart, max_points=8, since=None, cluster="")
    transformer.push(RawPoint(collector="net", time="2026-01-01T00:00:20Z", host="h", data={"summary": {"connections": [{"send_rate": 9.0, "recv_rate": 1.0}]}}))
    transformer.push(RawPoint(collector="new_io_usage", time="2026-01-01T00:00:10Z", host="h", data={"job_total": {"rchar_speed": 3.0, "wchar_speed": 4.0, "syscr": 100, "syscw": 200, "rchar": 1000, "wchar": 2000}, "job_latency": {"read_hist": [1], "write_hist": [1]}}))
    frames = [json.loads(chunk) for chunk in transformer.finish()]
    assert frames and all(frame["type"] == "section" for frame in frames)
    for frame in frames:
        validate_v1_frame(frame)
        assert frame["data"]["aggregation"] in AGGREGATION_VALUES
    assert {frame["data"]["aggregation"] for frame in frames} <= {"min", "max", "raw"}


def test_v1_validator_parses_v1_fixtures() -> None:
    samples = sorted(FIXTURE_DIR.glob("*.ndjson"))
    assert samples, "v1 基线 fixtures 缺失：backend/tests/fixtures/detail_v1/"
    for path in samples:
        with path.open(encoding="utf-8") as handle:
            frames = [validate_v1_frame(json.loads(line)) for line in handle if line.strip()]
        assert frames[0]["type"] == "meta"
        assert frames[0]["data"]["protocol_version"] == 1  # v1 基线数据本身仍是 v1
        assert frames[-1]["type"] == "done"


def test_v1_validator_tolerates_v2_additive_fields() -> None:
    """v1 fixture 帧注入 v2 计划的全部 additive 字段后，v1 验证器仍解析通过。"""
    samples = sorted(FIXTURE_DIR.glob("*.ndjson"))
    assert samples
    with samples[0].open(encoding="utf-8") as handle:
        raw_frames = [json.loads(line) for line in handle if line.strip()]
    meta = dict(raw_frames[0]["data"])
    meta.update({
        "protocol_version": PROTOCOL_VERSION,
        META_BUCKET_WIDTH_MS: 5000,
        META_TARGET_POINTS: 779,
        META_CHART_ID: "panel-job-cpu",
        META_REPRESENTATION: "bucket",
        META_TAIL_INCOMPLETE: False,
    })
    validate_v1_frame({"type": "meta", "data": meta})
    section = next(frame for frame in raw_frames if frame["type"] == "section")
    section_data = json.loads(json.dumps(section["data"]))
    section_data["payload"]["value"] = {"job_cpu": {"min": [1.0], "max": [2.0]}}  # v2 band 载荷形状
    validate_v1_frame({"type": "section", "data": section_data})
    done = dict(raw_frames[-1]["data"])
    done[META_TAIL_INCOMPLETE] = True
    validate_v1_frame({"type": "done", "data": done})


def test_full_stream_emits_v2_meta() -> None:
    async def run() -> None:
        def wire(request: httpx.Request) -> httpx.Response:
            collector = request.url.params["collector"]
            if collector == "cpumem":
                rows = [{"collector": "cpumem", "cluster": "c", "host": "a", "time": "2026-01-01T00:00:02Z", "data": {"summary": {"cpuPercent": 7}}}]
            else:
                rows = [{"collector": "new_io_usage", "cluster": "c", "host": "a", "time": "2026-01-01T00:00:02Z", "data": {"job_latency": {"read_hist": [1], "write_hist": [1]}}}]
            events = [
                {"type": "meta", "data": {}},
                {"type": "records", "data": {"records": rows, "returned": len(rows)}},
                {"type": "done", "data": {"complete": True, "truncated": False, "returned": len(rows), "stop_reason": "exhausted"}},
            ]
            return httpx.Response(200, headers={"content-type": "application/x-ndjson"}, content="".join(json.dumps(event) + "\n" for event in events))

        async with httpx.AsyncClient(transport=httpx.MockTransport(wire), base_url="http://tap") as http:
            client = StreamClient(http)
            from backend.services.detail_aggregation import selected_detail_stream

            frames = [
                json.loads(chunk)
                async for chunk in selected_detail_stream(
                    client, _query(), DetailSelection(outputs={"job_cpu": "resources", "job_io_latency": "fileio"}, max_points=4)
                )
            ]
        assert frames[0]["type"] == "meta"
        meta = frames[0]["data"]
        assert meta["protocol_version"] == PROTOCOL_VERSION
        assert meta[META_TARGET_POINTS] == 4
        assert meta[META_BUCKET_WIDTH_MS] is None  # populated by todo #6
        assert frames[-1]["type"] == "done"
        for frame in frames:
            validate_v1_frame(frame)

    anyio.run(run)
